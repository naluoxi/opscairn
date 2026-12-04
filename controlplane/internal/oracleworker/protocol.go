// Package oracleworker defines the private, bounded pipe protocol of an Oracle
// native-client process. It is not an HTTP service or an AI tool.
package oracleworker

import "errors"

const ProtocolVersion = 1

var ErrClientIdentity = errors.New("native client identity changed")

// OpenRequest is sent only through the child's private stdin, never arguments,
// environment variables or logs. A child loads one native library and exits;
// changing a profile requires a new child, never process-global reinitialization.
type OpenRequest struct {
	Protocol      int    `json:"protocol"`
	LibraryDir    string `json:"library_dir"`
	ClientVersion string `json:"client_version"`
	ConfigDir     string `json:"config_dir,omitempty"`
	TLSMode       string `json:"tls_mode,omitempty"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Service       string `json:"service"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	SQL           string `json:"sql"`
	TimeoutMS     int    `json:"timeout_ms"`
}

type Response struct {
	Protocol      int         `json:"protocol"`
	ClientVersion string      `json:"client_version,omitempty"`
	LoadedLibrary string      `json:"loaded_library,omitempty"`
	Columns       []string    `json:"columns,omitempty"`
	Rows          [][]*string `json:"rows,omitempty"`
	Truncated     bool        `json:"truncated"`
	ErrorCode     string      `json:"error_code,omitempty"`
}
