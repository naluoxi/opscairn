//go:build linux || darwin

package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func identityFiles(statePath string) []string {
	files := certPathsFor(statePath)
	return []string{statePath, files.Cert, files.Key, files.CA}
}

func privateIdentityFile(path string, allowEmpty bool) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || (!allowEmpty && info.Size() == 0) || info.Size() > 1024*1024 {
		return nil, errors.New("invalid identity file type, owner or permissions; files were retained")
	}
	return info, nil
}

func privateIdentityDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	absolute, absoluteErr := filepath.Abs(path)
	resolved, resolveErr := filepath.EvalSymlinks(absolute)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || stat.Uid != uint32(os.Geteuid()) || resolveErr != nil || absoluteErr != nil || resolved != absolute {
		return errors.New("invalid identity directory type, owner or permissions; files were retained")
	}
	return nil
}

func inspectLocalIdentity(statePath string) (int, *agentState, error) {
	directory := filepath.Dir(statePath)
	if err := privateIdentityDirectory(directory); err != nil {
		if os.IsNotExist(err) {
			return 0, nil, nil
		}
		return 0, nil, err
	}
	parts := 0
	for _, filename := range identityFiles(statePath) {
		if _, err := privateIdentityFile(filename, false); err == nil {
			parts++
		} else if !os.IsNotExist(err) {
			return 0, nil, err
		}
	}
	if _, err := privateIdentityFile(trustReceiptPath(statePath), false); err != nil && !os.IsNotExist(err) {
		return 0, nil, err
	}
	if _, err := privateIdentityFile(statePath+".lock", true); err != nil && !os.IsNotExist(err) {
		return 0, nil, err
	}
	if parts != 0 && parts != 4 {
		return 0, nil, errors.New("existing identity is incomplete; no files were moved and enrollment was not attempted. Verify and restore all four files from the same identity")
	}
	if parts == 0 {
		return 0, nil, nil
	}
	state, err := loadState(statePath)
	if err != nil {
		return 0, nil, errors.New("existing identity state is corrupt; files were retained without re-enrollment")
	}
	files := certPathsFor(statePath)
	certificate, certErr := os.ReadFile(files.Cert)
	key, keyErr := os.ReadFile(files.Key)
	defer clear(key)
	bundle, caErr := os.ReadFile(files.CA)
	pair, pairErr := tls.X509KeyPair(certificate, key)
	pool := x509.NewCertPool()
	if certErr != nil || keyErr != nil || caErr != nil || pairErr != nil || !pool.AppendCertsFromPEM(bundle) {
		return 0, nil, errors.New("existing certificate data is corrupt; files were retained without re-enrollment")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.Subject.CommonName != state.AgentID {
		return 0, nil, errors.New("existing certificate does not match the local Agent ID; files were retained")
	}
	return parts, state, nil
}

func checkUpdateIdentity(statePath, expectedID string) error {
	_, state, err := inspectLocalIdentity(statePath)
	if err != nil {
		return err
	}
	if state == nil || state.AgentID != expectedID {
		return errors.New("local identity does not match the Agent ID selected for update")
	}
	return nil
}
