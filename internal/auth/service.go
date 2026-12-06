package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sharukhh69/payment/internal/auth/authdb"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/postgres"
)

// Pre-computed dummy Argon2id hash used to equalize Login timing when an email
// does not exist.
const dummyArgon2Hash = "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// UserDTO is the public representation of a user (never containing PasswordHash).
type UserDTO struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

// TokenPair holds an access token and a rotating refresh token.
type TokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
}

// Service implements authentication, registration, and refresh token rotation.
type Service struct {
	pool       *pgxpool.Pool
	q          *authdb.Queries
	hasher     *PasswordHasher
	issuer     *TokenIssuer
	refreshTTL time.Duration
	logger     *slog.Logger
}

// NewService constructs an auth Service.
func NewService(
	pool *pgxpool.Pool,
	hasher *PasswordHasher,
	issuer *TokenIssuer,
	refreshTTL time.Duration,
	logger *slog.Logger,
) *Service {
	return &Service{
		pool:       pool,
		q:          authdb.New(pool),
		hasher:     hasher,
		issuer:     issuer,
		refreshTTL: refreshTTL,
		logger:     logger,
	}
}

func toUserDTO(u authdb.User) UserDTO {
	return UserDTO{
		ID:        u.ID,
		Email:     u.Email,
		CreatedAt: u.CreatedAt,
	}
}

func validateEmail(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > 254 {
		return "", false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return "", false
	}
	return trimmed, true
}

// Register creates a new user account with an Argon2id-hashed password.
func (s *Service) Register(ctx context.Context, rawEmail, password string) (UserDTO, error) {
	var ve apperr.ValidationError

	email, ok := validateEmail(rawEmail)
	if !ok {
		ve.Add("email", "must be a valid email address (<= 254 chars)")
	}
	if len(password) < 12 || len(password) > 128 {
		ve.Add("password", "must be between 12 and 128 characters")
	}
	if err := ve.Err(); err != nil {
		return UserDTO{}, err
	}

	hash, err := s.hasher.Hash(ctx, password)
	if err != nil {
		return UserDTO{}, fmt.Errorf("hash password: %w", err)
	}

	user, err := s.q.CreateUser(ctx, authdb.CreateUserParams{
		Email:        email,
		PasswordHash: hash,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return UserDTO{}, fmt.Errorf("email already registered: %w", apperr.ErrConflict)
		}
		return UserDTO{}, fmt.Errorf("create user: %w", err)
	}

	return toUserDTO(user), nil
}

// Login authenticates a user and starts a new refresh token family.
func (s *Service) Login(ctx context.Context, rawEmail, password string) (TokenPair, error) {
	email := strings.TrimSpace(rawEmail)
	if email == "" || password == "" {
		return TokenPair{}, apperr.ErrUnauthenticated
	}

	user, err := s.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			_, _ = s.hasher.Verify(ctx, password, dummyArgon2Hash)
			return TokenPair{}, apperr.ErrUnauthenticated
		}
		return TokenPair{}, fmt.Errorf("get user by email: %w", err)
	}

	ok, err := s.hasher.Verify(ctx, password, user.PasswordHash)
	if err != nil || !ok {
		return TokenPair{}, apperr.ErrUnauthenticated
	}

	rawRefresh, refreshHash, err := NewRefreshToken()
	if err != nil {
		return TokenPair{}, err
	}

	familyID := uuid.New()
	if _, err := s.q.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
		UserID:    user.ID,
		TokenHash: refreshHash,
		FamilyID:  familyID,
		ParentID:  nil,
		ExpiresAt: time.Now().UTC().Add(s.refreshTTL),
	}); err != nil {
		return TokenPair{}, fmt.Errorf("create refresh token: %w", err)
	}

	accessToken, err := s.issuer.IssueAccessToken(user.ID)
	if err != nil {
		return TokenPair{}, fmt.Errorf("issue access token: %w", err)
	}

	return TokenPair{
		AccessToken:  accessToken,
		RefreshToken: rawRefresh,
		TokenType:    "Bearer",
		ExpiresIn:    s.issuer.TTLSeconds(),
	}, nil
}

// Refresh rotates a refresh token. If an already-rotated token is presented,
// the entire token family is revoked and ErrUnauthenticated is returned.
func (s *Service) Refresh(ctx context.Context, rawRefreshToken string) (TokenPair, error) {
	if strings.TrimSpace(rawRefreshToken) == "" {
		return TokenPair{}, apperr.ErrUnauthenticated
	}

	tokenHash := HashRefreshToken(rawRefreshToken)
	var pair TokenPair
	var reuseDetected bool

	err := postgres.Retry(ctx, func() error {
		reuseDetected = false
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return fmt.Errorf("begin refresh tx: %w", err)
		}
		defer tx.Rollback(ctx)

		qtx := s.q.WithTx(tx)
		rt, err := qtx.GetRefreshTokenByHashForUpdate(ctx, tokenHash)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.ErrUnauthenticated
			}
			return fmt.Errorf("lock refresh token: %w", err)
		}

		if rt.RotatedAt != nil {
			if err := qtx.RevokeTokenFamily(ctx, rt.FamilyID); err != nil {
				return fmt.Errorf("revoke token family: %w", err)
			}
			if err := tx.Commit(ctx); err != nil {
				return fmt.Errorf("commit family revocation: %w", err)
			}
			reuseDetected = true
			if s.logger != nil {
				s.logger.WarnContext(ctx, "refresh token reuse detected; family revoked",
					"family_id", rt.FamilyID.String(),
					"user_id", rt.UserID.String(),
				)
			}
			return nil
		}

		if rt.RevokedAt != nil || time.Now().UTC().After(rt.ExpiresAt) {
			return apperr.ErrUnauthenticated
		}

		if err := qtx.RotateRefreshToken(ctx, rt.ID); err != nil {
			return fmt.Errorf("rotate refresh token: %w", err)
		}

		newRaw, newHash, err := NewRefreshToken()
		if err != nil {
			return err
		}

		parentID := rt.ID
		if _, err := qtx.CreateRefreshToken(ctx, authdb.CreateRefreshTokenParams{
			UserID:    rt.UserID,
			TokenHash: newHash,
			FamilyID:  rt.FamilyID,
			ParentID:  &parentID,
			ExpiresAt: time.Now().UTC().Add(s.refreshTTL),
		}); err != nil {
			return fmt.Errorf("insert child refresh token: %w", err)
		}

		accessToken, err := s.issuer.IssueAccessToken(rt.UserID)
		if err != nil {
			return fmt.Errorf("issue access token: %w", err)
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit refresh tx: %w", err)
		}

		pair = TokenPair{
			AccessToken:  accessToken,
			RefreshToken: newRaw,
			TokenType:    "Bearer",
			ExpiresIn:    s.issuer.TTLSeconds(),
		}
		return nil
	})
	if err != nil {
		return TokenPair{}, err
	}
	if reuseDetected {
		return TokenPair{}, apperr.ErrUnauthenticated
	}
	return pair, nil
}

// Logout revokes the refresh token family associated with rawRefreshToken.
func (s *Service) Logout(ctx context.Context, rawRefreshToken string) error {
	if strings.TrimSpace(rawRefreshToken) == "" {
		return nil
	}
	return s.q.RevokeTokenFamilyByHash(ctx, HashRefreshToken(rawRefreshToken))
}

// Me returns the profile of the authenticated user.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (UserDTO, error) {
	user, err := s.q.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserDTO{}, apperr.ErrNotFound
		}
		return UserDTO{}, fmt.Errorf("get user: %w", err)
	}
	return toUserDTO(user), nil
}
