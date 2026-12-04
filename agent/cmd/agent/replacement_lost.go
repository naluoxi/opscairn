//go:build darwin || windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

type lostIdentityAttempt struct {
	OldAgentID  string `json:"expected_old_agent_id"`
	TokenDigest string `json:"token_digest"`
	NewAgentID  string `json:"new_agent_id,omitempty"`
}

func checkLocalIdentity(string) error {
	return errors.New("only Linux supports the local identity check for a standard installation")
}

func replacementMarker(statePath string) string { return statePath + ".replacement-attempt.json" }

func recoveryDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func readLostIdentityAttempt(statePath string) (*lostIdentityAttempt, error) {
	name := replacementMarker(statePath)
	if err := recoveryAuxiliaryFile(name, false); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	raw, err := os.ReadFile(name)
	var attempt lostIdentityAttempt
	if err != nil || json.Unmarshal(raw, &attempt) != nil || !recoveryAgentID(attempt.OldAgentID) ||
		!validRecoveryDigest(attempt.TokenDigest) || (attempt.NewAgentID != "" && !recoveryAgentID(attempt.NewAgentID)) {
		return nil, errors.New("invalid recovery attempt record; inspect the record before continuing")
	}
	return &attempt, nil
}

func validRecoveryDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size
}

func recoveryAgentID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func preflightReplacement(statePath, expectedOldID, token string) error {
	if !recoveryAgentID(expectedOldID) || token == "" {
		return errors.New("recovery requires the exact previous Agent ID and a one-time token")
	}
	dir := filepath.Dir(statePath)
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil || (resolved != absolute && !sameRecoveryPath(resolved, absolute)) {
		return errors.New("the identity directory is inaccessible or reached through a link")
	}
	info, err := os.Lstat(absolute)
	if err != nil || !info.IsDir() {
		return errors.New("invalid identity directory")
	}
	if err := validateRecoveryDirectory(absolute); err != nil {
		return err
	}
	files := certPathsFor(statePath)
	for _, path := range []string{statePath, files.Cert, files.Key, files.CA} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return errors.New("recovery requires all four identity files to be absent; existing or unverifiable files were retained")
		}
	}
	for _, aux := range []string{trustReceiptPath(statePath), statePath + ".lock"} {
		if err := recoveryAuxiliaryFile(aux, strings.HasSuffix(aux, ".lock")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	attempt, err := readLostIdentityAttempt(statePath)
	if err != nil {
		return err
	}
	if attempt != nil {
		if attempt.TokenDigest == recoveryDigest(token) || (attempt.NewAgentID != "" && expectedOldID != attempt.NewAgentID) {
			return errors.New("a recovery attempt already exists; check Panel and use a newly issued command for the original identity")
		}
	}
	return nil
}

// main holds the Agent's identity lock across the marker write and enrollment.
// The marker is written before any network request and blocks token replay.
func beginReplacement(statePath, expectedOldID, token string) (string, error) {
	if err := preflightReplacement(statePath, expectedOldID, token); err != nil {
		return "", err
	}
	backup, err := os.MkdirTemp(filepath.Dir(statePath), ".recovery-")
	if err != nil {
		return "", err
	}
	attempt := lostIdentityAttempt{OldAgentID: expectedOldID, TokenDigest: recoveryDigest(token)}
	raw, err := json.Marshal(attempt)
	if err != nil {
		return backup, err
	}
	if err := atomicIdentityFile(replacementMarker(statePath), raw); err != nil {
		return backup, err
	}
	receipt := trustReceiptPath(statePath)
	if err := os.Rename(receipt, filepath.Join(backup, filepath.Base(receipt))); err != nil && !os.IsNotExist(err) {
		return backup, err
	}
	return backup, nil
}

func finishReplacement(statePath, expectedOldID string) error {
	state, err := loadState(statePath)
	if err != nil || !recoveryAgentID(state.AgentID) || state.AgentID == expectedOldID {
		return errors.New("new identity not confirmed; check the local identity files and Panel")
	}
	attempt, err := readLostIdentityAttempt(statePath)
	if err != nil || attempt == nil || attempt.OldAgentID != expectedOldID {
		return errors.New("cannot complete the recovery record; check the local identity files and Panel")
	}
	attempt.NewAgentID = state.AgentID
	data, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	return atomicIdentityFile(replacementMarker(statePath), data)
}
