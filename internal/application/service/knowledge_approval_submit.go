package service

import (
	"context"
	"io"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// This file hosts the small adapters every knowledge mutation entry point uses
// to consult the approval gate. Keeping the calls in one place makes the
// coverage auditable: a write path either calls one of these helpers or is a
// documented system writer.

// submitApprovalOrExecute consults the gate; when the KB requires approval it
// returns (decision, true) and the caller must surface the approval-required
// error without executing anything.
func submitApprovalOrExecute(ctx context.Context, gate interfaces.KnowledgeApprovalGate, cmd *types.ApprovalMutationCommand) (*types.ApprovalDecision, bool, error) {
	if gate == nil {
		return nil, false, nil
	}
	decision, err := gate.CheckAndSubmit(ctx, cmd)
	if err != nil {
		return nil, true, err
	}
	if decision != nil && decision.Submitted {
		return decision, true, nil
	}
	return decision, false, nil
}

// approvalAttachmentFromHeader stages an uploaded file into the gate's
// attachment format (bytes + metadata).
func approvalAttachmentFromHeader(file io.Reader, fileName, mimeType string) (*types.ApprovalPendingAttachment, error) {
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	return &types.ApprovalPendingAttachment{
		Data:         data,
		FileName:     fileName,
		MimeType:     mimeType,
		OriginalName: fileName,
	}, nil
}

// approvalRequiredError builds the user-facing "submitted for approval"
// error carrying the created request identifiers.
func approvalRequiredError(decision *types.ApprovalDecision, message string) error {
	requestID, batchID, status := "", "", "pending"
	if decision != nil {
		requestID, batchID = decision.RequestID, decision.BatchID
		if decision.Status != "" {
			status = decision.Status
		}
	}
	return werrors.NewApprovalRequiredErrorWithStatus(message, requestID, batchID, status)
}

// submitApprovalOrExecuteLogged wraps submitApprovalOrExecute with the shared
// log line so request IDs show up in normal operation logs.
func submitApprovalOrExecuteLogged(ctx context.Context, gate interfaces.KnowledgeApprovalGate, cmd *types.ApprovalMutationCommand, what string) (*types.ApprovalDecision, bool, error) {
	decision, submitted, err := submitApprovalOrExecute(ctx, gate, cmd)
	if submitted && err == nil && decision != nil {
		logger.Infof(ctx, "[approval] %s deferred to request %s (batch %s)", what, decision.RequestID, decision.BatchID)
	}
	return decision, submitted, err
}
