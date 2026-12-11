package auth

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	authv1 "github.com/sharukhh69/payment/gen/auth/v1"
	"github.com/sharukhh69/payment/internal/platform/apperr"
)

// GRPCServer implements authv1.AuthServiceServer for internal user lookups.
type GRPCServer struct {
	authv1.UnimplementedAuthServiceServer
	svc *Service
}

// NewGRPCServer creates an auth gRPC server backed by svc.
func NewGRPCServer(svc *Service) *GRPCServer {
	return &GRPCServer{svc: svc}
}

// GetUser looks up a user by ID.
func (s *GRPCServer) GetUser(ctx context.Context, req *authv1.GetUserRequest) (*authv1.GetUserResponse, error) {
	uid, err := uuid.Parse(req.GetUserId())
	if err != nil || uid == uuid.Nil {
		var ve apperr.ValidationError
		ve.Add("user_id", "must be a valid non-nil UUID")
		return nil, ve.Err()
	}

	user, err := s.svc.Me(ctx, uid)
	if err != nil {
		return nil, err
	}

	return &authv1.GetUserResponse{
		User: &authv1.User{
			Id:         user.ID.String(),
			Email:      user.Email,
			CreateTime: timestamppb.New(user.CreatedAt),
		},
	}, nil
}
