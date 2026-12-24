// Package filemanagement defines the human file-panel protocol. It is separate
// from AI execution tools and carries no permission or approval decisions.
package filemanagement

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SFTPEOFCapability advertises an explicit EOF after all SFTP responses.
const SFTPEOFCapability = "sftp-eof-v1"

const MoveCapability = "file-move-v1"

const Capability = "file-management-v1"
const UploadCapability = "file-upload-v1"
const TextCapability = "file-text-v1"
const MaxUploadBytes int64 = 1 << 30
const UploadComplete byte = 0
const MaxTextBytes = 1 << 20
const MaxMessageBytes = 8 << 20

type Request struct {
	Size        int64  `json:"size,omitempty"`
	Overwrite   bool   `json:"overwrite,omitempty"`
	Operation   string `json:"operation"`
	Path        string `json:"path"`
	Destination string `json:"destination,omitempty"`
	NewName     string `json:"new_name,omitempty"`
	Version     string `json:"version,omitempty"`
	Content     string `json:"content,omitempty"`
	Permissions uint32 `json:"permissions,omitempty"`
}

type Response struct {
	Ready               bool    `json:"ready,omitempty"`
	Error               string  `json:"error,omitempty"`
	Path                string  `json:"path,omitempty"`
	Version             string  `json:"version,omitempty"`
	Content             string  `json:"content,omitempty"`
	Size                int64   `json:"size"`
	Directory           bool    `json:"directory"`
	Permissions         uint32  `json:"permissions"`
	PreviousPermissions *uint32 `json:"previous_permissions,omitempty"`
	PreviousPath        string  `json:"previous_path,omitempty"`
}

func ValidName(name string) bool {
	if name == "." || name == ".." || len(name) > 255 || strings.TrimSpace(name) == "" || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\") {
		return false
	}
	for _, character := range name {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func ValidText(content []byte) bool {
	if len(content) > MaxTextBytes || !utf8.Valid(content) {
		return false
	}
	for _, character := range content {
		if character < 0x20 && character != '\t' && character != '\r' && character != '\n' || character == 0x7f {
			return false
		}
	}
	return true
}
