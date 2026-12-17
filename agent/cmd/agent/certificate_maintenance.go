package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"google.golang.org/grpc"
)

type trustReceipt struct {
	Revision int64  `json:"revision"`
	SHA256   string `json:"sha256"`
}

func trustReceiptPath(statePath string) string {
	return strings.TrimSuffix(statePath, filepath.Ext(statePath)) + "-trust.json"
}

func certificateMaintenance(ctx context.Context, endpoint, statePath string, updates *updateOptions) {
	delay := time.Duration(0)
	backoff := time.Minute
	for {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		updates.renewal.Lock()
		err := refreshIdentity(ctx, endpoint, statePath)
		updates.renewal.Unlock()
		if err != nil {
			// Never log an RPC body, key, registration token or driver error.
			log.Print("Agent identity maintenance did not complete. Keeping the current identity and retrying later without re-enrollment.")
			delay = backoff + time.Duration(rand.IntN(30))*time.Second
			backoff *= 2
			if backoff > time.Hour {
				backoff = time.Hour
			}
			continue
		}
		backoff = time.Minute
		// Trust propagation is independent from certificate lifetime. Issuance
		// occurs only inside the 30-day window or after signing-CA cutover.
		delay = 5*time.Minute + time.Duration(rand.IntN(60))*time.Second
	}
}

func refreshIdentity(ctx context.Context, endpoint, statePath string) error {
	state, err := loadState(statePath)
	if err != nil {
		return err
	}
	cf := certPathsFor(statePath)
	for attempt := 0; attempt < 2; attempt++ {
		ca, err := os.ReadFile(cf.CA)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(ca)
		var receipt trustReceipt
		if content, err := os.ReadFile(trustReceiptPath(statePath)); err == nil {
			if json.Unmarshal(content, &receipt) != nil || receipt.SHA256 != hex.EncodeToString(hash[:]) {
				receipt = trustReceipt{}
			}
		}
		transport, err := mtlsCredentials(cf)
		if err != nil {
			return err
		}
		connection, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(transport))
		if err != nil {
			return err
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		response, err := agentv1.NewAgentChannelClient(connection).RenewCertificate(callCtx, &agentv1.RenewCertificateRequest{TrustedRevision: receipt.Revision})
		cancel()
		connection.Close()
		if err != nil {
			return err
		}
		if response.GetTrustRevision() <= 0 || len(response.GetCaBundlePem()) > 64*1024 {
			return errors.New("信任更新无效")
		}
		bundle := []byte(response.GetCaBundlePem())
		remaining := bundle
		count := 0
		for len(bytes.TrimSpace(remaining)) > 0 {
			block, rest := pem.Decode(remaining)
			if block == nil || block.Type != "CERTIFICATE" {
				return errors.New("CA 集合无效")
			}
			certificate, err := x509.ParseCertificate(block.Bytes)
			if err != nil || !certificate.IsCA || certificate.CheckSignatureFrom(certificate) != nil || time.Now().Before(certificate.NotBefore) || !time.Now().Before(certificate.NotAfter) {
				return errors.New("CA 集合无效或已到期")
			}
			count++
			remaining = rest
		}
		if count < 1 || count > 2 {
			return errors.New("CA 集合数量无效")
		}
		if receipt.Revision == response.GetTrustRevision() && !bytes.Equal(ca, bundle) {
			return errors.New("同一信任版本内容发生变化")
		}
		certificate := []byte(response.GetClientCertPem())
		if len(certificate) > 16*1024 {
			return errors.New("续签证书大小无效")
		}
		if len(certificate) > 0 {
			if err := validateRenewedCertificate(cf, state.AgentID, certificate, bundle); err != nil {
				return err
			}
		}
		if !bytes.Equal(ca, bundle) {
			if err := atomicIdentityFile(cf.CA, bundle); err != nil {
				return err
			}
		}
		if len(certificate) > 0 {
			if err := saveRenewedCertificate(cf, state.AgentID, certificate); err != nil {
				return err
			}
		}
		bundleHash := sha256.Sum256(bundle)
		next := trustReceipt{Revision: response.GetTrustRevision(), SHA256: hex.EncodeToString(bundleHash[:])}
		encoded, _ := json.Marshal(next)
		if receipt != next {
			if err := atomicIdentityFile(trustReceiptPath(statePath), encoded); err != nil {
				return err
			}
		} else if len(certificate) == 0 {
			return nil
		}
		// A fresh authenticated connection acknowledges the persisted bundle and
		// proves the persisted certificate is actually used. No token is involved.
	}
	return nil
}
