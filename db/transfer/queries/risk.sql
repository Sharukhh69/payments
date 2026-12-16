-- name: InsertRiskAssessment :one
INSERT INTO transfer_risk_assessments (transfer_id, decision, score, reasons, evaluated_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (transfer_id) DO NOTHING
RETURNING id, transfer_id, decision, score, reasons, evaluated_at, reviewed_by, review_action, review_note, reviewed_at;

-- name: GetRiskAssessmentByTransferID :one
SELECT id, transfer_id, decision, score, reasons, evaluated_at, reviewed_by, review_action, review_note, reviewed_at
FROM transfer_risk_assessments
WHERE transfer_id = $1;

-- name: RecordRiskReview :one
UPDATE transfer_risk_assessments
SET reviewed_by = $2,
    review_action = $3,
    review_note = $4,
    reviewed_at = now()
WHERE transfer_id = $1
RETURNING id, transfer_id, decision, score, reasons, evaluated_at, reviewed_by, review_action, review_note, reviewed_at;
