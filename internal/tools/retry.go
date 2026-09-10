package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/divyam234/codeforge/internal/storage"
)

const operationReplayTTL = 24 * time.Hour

var operationIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func withOperationReplay[T any](ctx context.Context, r *Registry, cwd, tool, operationID string, input any, call func() (T, error)) (T, bool, error) {
	var zero T
	operationID = strings.TrimSpace(operationID)
	if operationID == "" || r.Store == nil {
		value, err := call()
		return value, false, err
	}
	if !operationIDPattern.MatchString(operationID) {
		return zero, false, errors.New("operation_id must be 1-128 characters using letters, digits, dot, underscore, colon, or hyphen")
	}
	r.operationMu.Lock()
	defer r.operationMu.Unlock()
	scope, err := r.workflowScope(ctx, cwd)
	if err != nil {
		return zero, false, err
	}
	inputHash, err := operationInputHash(input)
	if err != nil {
		return zero, false, err
	}
	record, ok, err := r.Store.OperationResult(ctx, scope.ID, tool, operationID, operationReplayTTL)
	if err != nil {
		return zero, false, fmt.Errorf("load operation replay: %w", err)
	}
	if ok {
		if record.InputHash != inputHash {
			return zero, false, fmt.Errorf("operation_id %q was already used with different input", operationID)
		}
		var output T
		if err := json.Unmarshal([]byte(record.OutputJSON), &output); err != nil {
			return zero, false, fmt.Errorf("decode operation replay: %w", err)
		}
		return output, true, nil
	}
	output, err := call()
	if err != nil {
		return output, false, err
	}
	data, err := json.Marshal(output)
	if err != nil {
		return zero, false, fmt.Errorf("encode operation result: %w", err)
	}
	var resultObject map[string]any
	if json.Unmarshal(data, &resultObject) == nil {
		if applied, ok := resultObject["applied"].(bool); ok && !applied {
			return output, false, nil
		}
	}
	if err := r.Store.SaveOperationResult(ctx, storage.OperationRecord{
		WorkspaceID: scope.ID,
		Tool:        tool,
		OperationID: operationID,
		InputHash:   inputHash,
		OutputJSON:  string(data),
	}, operationReplayTTL); err != nil {
		return zero, false, fmt.Errorf("save operation replay: %w", err)
	}
	return output, false, nil
}

func operationInputHash(input any) (string, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("encode operation input: %w", err)
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		return "", fmt.Errorf("normalize operation input: %w", err)
	}
	delete(object, "operation_id")
	normalized, err := json.Marshal(object)
	if err != nil {
		return "", fmt.Errorf("encode normalized operation input: %w", err)
	}
	hash := sha256.Sum256(normalized)
	return hex.EncodeToString(hash[:]), nil
}
