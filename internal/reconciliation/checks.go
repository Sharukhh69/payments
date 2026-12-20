package reconciliation

import (
	"fmt"
	"sort"

	"github.com/google/uuid"
)

// checkPerCurrencyZeroSum verifies SUM(debits) == SUM(credits) for every currency.
func checkPerCurrencyZeroSum(sums []CurrencySum) []Discrepancy {
	var out []Discrepancy
	for _, s := range sums {
		delta := s.TotalDebits - s.TotalCredits
		if delta != 0 {
			out = append(out, Discrepancy{
				CheckType:      CheckPerCurrencyZeroSum,
				Severity:       SeverityCritical,
				Currency:       s.Currency,
				ExpectedAmount: s.TotalDebits,
				ActualAmount:   s.TotalCredits,
				DeltaAmount:    delta,
				EntityID:       s.Currency,
				Details: map[string]any{
					"total_debits":  s.TotalDebits,
					"total_credits": s.TotalCredits,
				},
			})
		}
	}
	return out
}

// checkAccountBalances verifies every account's view balance matches its replayed
// ledger entries, and ensures no user wallet has a negative balance.
func checkAccountBalances(accounts []AccountBalanceCheck) []Discrepancy {
	var out []Discrepancy
	for _, a := range accounts {
		if a.ViewBalance != a.ReplayedBalance {
			out = append(out, Discrepancy{
				CheckType:      CheckBalanceReplay,
				Severity:       SeverityCritical,
				Currency:       a.Currency,
				ExpectedAmount: a.ReplayedBalance,
				ActualAmount:   a.ViewBalance,
				DeltaAmount:    a.ViewBalance - a.ReplayedBalance,
				EntityID:       a.ID.String(),
				Details: map[string]any{
					"account_kind":     a.Kind,
					"account_name":     a.Name,
					"replayed_balance": a.ReplayedBalance,
					"view_balance":     a.ViewBalance,
				},
			})
		}
		if a.Kind == "wallet" && a.ReplayedBalance < 0 {
			out = append(out, Discrepancy{
				CheckType:      CheckNegativeWalletBalance,
				Severity:       SeverityCritical,
				Currency:       a.Currency,
				ExpectedAmount: 0,
				ActualAmount:   a.ReplayedBalance,
				DeltaAmount:    a.ReplayedBalance,
				EntityID:       a.ID.String(),
				Details: map[string]any{
					"account_name":     a.Name,
					"replayed_balance": a.ReplayedBalance,
				},
			})
		}
	}
	return out
}

// checkTransfersAndHolds reconciles transfers against wallet holds and ledger entries.
func checkTransfersAndHolds(
	transfers []TransferRecord,
	stuckTransfers []TransferRecord,
	holdsByID map[uuid.UUID]WalletHold,
	txEntries map[uuid.UUID][]LedgerEntry,
	transfersByID map[uuid.UUID]TransferRecord,
) []Discrepancy {
	var out []Discrepancy

	for _, t := range transfers {
		switch t.State {
		case "completed":
			out = append(out, checkCompletedTransfer(t, holdsByID, txEntries)...)
		case "reversed":
			h, ok := holdsByID[t.ID]
			if !ok || h.Status != "released" || h.SettleTxID == nil {
				status := "missing"
				if ok {
					status = h.Status
				}
				out = append(out, Discrepancy{
					CheckType:      CheckMissingLedgerPosting,
					Severity:       SeverityCritical,
					Currency:       t.Currency,
					ExpectedAmount: t.Amount,
					ActualAmount:   0,
					DeltaAmount:    -t.Amount,
					EntityID:       t.ID.String(),
					Details: map[string]any{
						"transfer_state": t.State,
						"hold_status":    status,
						"reason":         "reversed transfer missing released hold",
					},
				})
			}
		}
	}

	// Flag sagas stuck in intermediate states past the SLA threshold.
	for _, t := range stuckTransfers {
		out = append(out, Discrepancy{
			CheckType:      CheckStuckSaga,
			Severity:       SeverityWarning,
			Currency:       t.Currency,
			ExpectedAmount: t.Amount,
			ActualAmount:   0,
			DeltaAmount:    0,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"transfer_state": t.State,
				"updated_at":     t.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
			},
		})
	}

	// Flag orphaned holds or holds whose state diverges from their transfer.
	holdIDs := make([]uuid.UUID, 0, len(holdsByID))
	for id := range holdsByID {
		holdIDs = append(holdIDs, id)
	}
	sort.Slice(holdIDs, func(i, j int) bool {
		return holdIDs[i].String() < holdIDs[j].String()
	})

	for _, id := range holdIDs {
		h := holdsByID[id]
		t, ok := transfersByID[id]
		if !ok {
			out = append(out, Discrepancy{
				CheckType:      CheckOrphanedLedgerPosting,
				Severity:       SeverityCritical,
				Currency:       h.Currency,
				ExpectedAmount: 0,
				ActualAmount:   h.Amount,
				DeltaAmount:    h.Amount,
				EntityID:       h.ID.String(),
				Details: map[string]any{
					"hold_status": h.Status,
					"wallet_id":   h.WalletID.String(),
					"reason":      "wallet hold has no matching transfer record",
				},
			})
			continue
		}

		if (h.Status == "captured" && (t.State == "failed" || t.State == "reversed" || t.State == "pending")) ||
			(h.Status == "held" && (t.State == "completed" || t.State == "failed" || t.State == "reversed")) {
			out = append(out, Discrepancy{
				CheckType:      CheckOrphanedLedgerPosting,
				Severity:       SeverityCritical,
				Currency:       h.Currency,
				ExpectedAmount: 0,
				ActualAmount:   h.Amount,
				DeltaAmount:    h.Amount,
				EntityID:       h.ID.String(),
				Details: map[string]any{
					"hold_status":    h.Status,
					"transfer_state": t.State,
					"reason":         "hold status diverges from transfer state",
				},
			})
		}
	}

	return out
}

func checkCompletedTransfer(t TransferRecord, holdsByID map[uuid.UUID]WalletHold, txEntries map[uuid.UUID][]LedgerEntry) []Discrepancy {
	h, ok := holdsByID[t.ID]
	if !ok {
		return []Discrepancy{{
			CheckType:      CheckMissingLedgerPosting,
			Severity:       SeverityCritical,
			Currency:       t.Currency,
			ExpectedAmount: t.Amount,
			ActualAmount:   0,
			DeltaAmount:    -t.Amount,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"transfer_state": t.State,
				"reason":         "completed transfer has no matching wallet hold",
			},
		}}
	}

	if h.Status != "captured" || h.SettleTxID == nil {
		return []Discrepancy{{
			CheckType:      CheckMissingLedgerPosting,
			Severity:       SeverityCritical,
			Currency:       t.Currency,
			ExpectedAmount: t.Amount,
			ActualAmount:   0,
			DeltaAmount:    -t.Amount,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"transfer_state": t.State,
				"hold_status":    h.Status,
				"reason":         "completed transfer hold is not captured",
			},
		}}
	}

	var out []Discrepancy

	// Verify source debit on hold_tx_id.
	holdDebit, holdCurrencyMatch := sumAccountEntry(txEntries[h.HoldTxID], t.FromWalletID, "debit", t.Currency)
	if holdDebit == 0 && !holdCurrencyMatch {
		out = append(out, Discrepancy{
			CheckType:      CheckMissingLedgerPosting,
			Severity:       SeverityCritical,
			Currency:       t.Currency,
			ExpectedAmount: t.Amount,
			ActualAmount:   0,
			DeltaAmount:    -t.Amount,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"hold_tx_id":     h.HoldTxID.String(),
				"from_wallet_id": t.FromWalletID.String(),
				"reason":         "missing source wallet debit entry on hold transaction",
			},
		})
	} else if holdDebit != t.Amount {
		out = append(out, Discrepancy{
			CheckType:      CheckAmountCurrencyMismatch,
			Severity:       SeverityCritical,
			Currency:       t.Currency,
			ExpectedAmount: t.Amount,
			ActualAmount:   holdDebit,
			DeltaAmount:    holdDebit - t.Amount,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"side":           "source_debit",
				"hold_tx_id":     h.HoldTxID.String(),
				"from_wallet_id": t.FromWalletID.String(),
			},
		})
	}

	// Verify destination credit on settle_tx_id.
	targetCurr := t.EffectiveTargetCurrency()
	targetAmt := t.EffectiveTargetAmount()
	settleCredit, settleCurrencyMatch := sumAccountEntry(txEntries[*h.SettleTxID], t.ToWalletID, "credit", targetCurr)
	if settleCredit == 0 && !settleCurrencyMatch {
		out = append(out, Discrepancy{
			CheckType:      CheckMissingLedgerPosting,
			Severity:       SeverityCritical,
			Currency:       targetCurr,
			ExpectedAmount: targetAmt,
			ActualAmount:   0,
			DeltaAmount:    -targetAmt,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"settle_tx_id": *h.SettleTxID,
				"to_wallet_id": t.ToWalletID.String(),
				"reason":       "missing destination wallet credit entry on settle transaction",
			},
		})
	} else if settleCredit != targetAmt {
		out = append(out, Discrepancy{
			CheckType:      CheckAmountCurrencyMismatch,
			Severity:       SeverityCritical,
			Currency:       targetCurr,
			ExpectedAmount: targetAmt,
			ActualAmount:   settleCredit,
			DeltaAmount:    settleCredit - targetAmt,
			EntityID:       t.ID.String(),
			Details: map[string]any{
				"side":         "target_credit",
				"settle_tx_id": *h.SettleTxID,
				"to_wallet_id": t.ToWalletID.String(),
			},
		})
	}

	return out
}

func sumAccountEntry(entries []LedgerEntry, accountID uuid.UUID, direction, currency string) (int64, bool) {
	var total int64
	var matched bool
	for _, e := range entries {
		if e.AccountID == accountID && e.Direction == direction && e.Currency == currency {
			total += e.Amount
			matched = true
		}
	}
	return total, matched
}

// checkFXClearing verifies that cross-currency transfers have matching fx_clearing
// entries in their settle transaction and that aggregate fx_clearing movements in
// the window match completed FX transfers.
func checkFXClearing(transfers []TransferRecord, holdsByID map[uuid.UUID]WalletHold, txEntries map[uuid.UUID][]LedgerEntry, fxMovements []FXClearingMovement) []Discrepancy {
	var out []Discrepancy

	expectedCredits := make(map[string]int64)
	expectedDebits := make(map[string]int64)

	for _, t := range transfers {
		if t.State != "completed" || !t.IsFX() {
			continue
		}
		targetCurr := t.EffectiveTargetCurrency()
		targetAmt := t.EffectiveTargetAmount()
		expectedCredits[t.Currency] += t.Amount
		expectedDebits[targetCurr] += targetAmt

		h, ok := holdsByID[t.ID]
		if !ok || h.SettleTxID == nil {
			continue
		}
		entries := txEntries[*h.SettleTxID]

		var srcFXCredit, dstFXDebit int64
		for _, e := range entries {
			if e.AccountKind == "system" && e.AccountName == "fx_clearing" {
				if e.Currency == t.Currency && e.Direction == "credit" {
					srcFXCredit += e.Amount
				}
				if e.Currency == targetCurr && e.Direction == "debit" {
					dstFXDebit += e.Amount
				}
			}
		}

		if srcFXCredit != t.Amount {
			out = append(out, Discrepancy{
				CheckType:      CheckFXClearingMismatch,
				Severity:       SeverityCritical,
				Currency:       t.Currency,
				ExpectedAmount: t.Amount,
				ActualAmount:   srcFXCredit,
				DeltaAmount:    srcFXCredit - t.Amount,
				EntityID:       t.ID.String(),
				Details: map[string]any{
					"side":         "fx_clearing_source_credit",
					"settle_tx_id": h.SettleTxID.String(),
				},
			})
		}
		if dstFXDebit != targetAmt {
			out = append(out, Discrepancy{
				CheckType:      CheckFXClearingMismatch,
				Severity:       SeverityCritical,
				Currency:       targetCurr,
				ExpectedAmount: targetAmt,
				ActualAmount:   dstFXDebit,
				DeltaAmount:    dstFXDebit - targetAmt,
				EntityID:       t.ID.String(),
				Details: map[string]any{
					"side":         "fx_clearing_target_debit",
					"settle_tx_id": h.SettleTxID.String(),
				},
			})
		}
	}

	// Verify aggregate fx_clearing movements per currency in the window.
	actualCredits := make(map[string]int64, len(fxMovements))
	actualDebits := make(map[string]int64, len(fxMovements))
	currSet := make(map[string]struct{})
	for _, m := range fxMovements {
		actualCredits[m.Currency] = m.TotalCredits
		actualDebits[m.Currency] = m.TotalDebits
		currSet[m.Currency] = struct{}{}
	}
	for c := range expectedCredits {
		currSet[c] = struct{}{}
	}
	for c := range expectedDebits {
		currSet[c] = struct{}{}
	}

	currencies := make([]string, 0, len(currSet))
	for c := range currSet {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)

	for _, c := range currencies {
		expC := expectedCredits[c]
		actC := actualCredits[c]
		if expC != actC {
			out = append(out, Discrepancy{
				CheckType:      CheckFXClearingMismatch,
				Severity:       SeverityCritical,
				Currency:       c,
				ExpectedAmount: expC,
				ActualAmount:   actC,
				DeltaAmount:    actC - expC,
				EntityID:       fmt.Sprintf("fx_clearing:%s:credit", c),
				Details: map[string]any{
					"direction": "credit",
					"scope":     "window_aggregate",
				},
			})
		}
		expD := expectedDebits[c]
		actD := actualDebits[c]
		if expD != actD {
			out = append(out, Discrepancy{
				CheckType:      CheckFXClearingMismatch,
				Severity:       SeverityCritical,
				Currency:       c,
				ExpectedAmount: expD,
				ActualAmount:   actD,
				DeltaAmount:    actD - expD,
				EntityID:       fmt.Sprintf("fx_clearing:%s:debit", c),
				Details: map[string]any{
					"direction": "debit",
					"scope":     "window_aggregate",
				},
			})
		}
	}

	return out
}
