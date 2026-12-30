package fileaccess

import (
	"bytes"
	"encoding/json"
	"io"
	"path"
	"strings"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// PersonalCopy contains the exact endpoints shown for human confirmation.
// There is no account selector, second asset, overwrite flag, or shell expansion.
type PersonalCopy struct {
	Direction  string   `json:"direction"`
	SpacePath  string   `json:"space_path"`
	AssetPath  string   `json:"asset_path"`
	Agent      string   `json:"agent_id,omitempty"`
	Connection idgen.ID `json:"connection_id,omitempty"`
}

func validCopyText(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	})
}

func validCopyLocation(name string, personal, directory bool) bool {
	if !path.IsAbs(name) || path.Clean(name) != name || len(name) > 4096 || !validCopyText(name) || strings.ContainsRune(name, '\\') || personal && strings.ContainsRune(name, ':') {
		return false
	}
	return directory || name != "/" && ValidName(path.Base(name))
}

func ValidPersonalPath(name string) bool { return validCopyLocation(name, true, true) }

func validCopyAsset(agent string, connection idgen.ID) bool {
	return (agent != "") != (connection > 0) && connection >= 0 && len(agent) <= 128 && !strings.ContainsAny(agent, " /:") && validCopyText(agent)
}

func decodeCopyArgs(raw json.RawMessage, out any) bool {
	if len(raw) == 0 || len(raw) > 16*1024 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(out) == nil && dec.Decode(new(any)) == io.EOF
}

func ParsePersonalCopy(raw json.RawMessage) (PersonalCopy, bool) {
	var order PersonalCopy
	ok := decodeCopyArgs(raw, &order) && (order.Direction == SpaceToAsset || order.Direction == AssetToSpace) &&
		validCopyLocation(order.SpacePath, true, false) && validCopyLocation(order.AssetPath, false, false) && validCopyAsset(order.Agent, order.Connection)
	return order, ok
}

// CopyDirectory exposes one authorized directory's names, never file contents.
type CopyDirectory struct {
	Scope      string   `json:"scope"`
	Path       string   `json:"path"`
	Agent      string   `json:"agent_id,omitempty"`
	Connection idgen.ID `json:"connection_id,omitempty"`
	Offset     int      `json:"offset,omitempty"`
}

func ParseCopyDirectory(raw json.RawMessage) (CopyDirectory, bool) {
	var d CopyDirectory
	ok := decodeCopyArgs(raw, &d) && d.Offset >= 0 && d.Offset <= MaxEntries && validCopyLocation(d.Path, d.Scope == "personal", true) &&
		(d.Scope == "personal" && d.Agent == "" && d.Connection == 0 || d.Scope == "asset" && validCopyAsset(d.Agent, d.Connection))
	return d, ok
}

type PersonalSnapshot struct {
	OriginName string   `json:"origin_name,omitempty"`
	Version    string   `json:"version"`
	OriginHost idgen.ID `json:"origin_host,omitempty"`
}
type CopyReceipt struct {
	PublishedVersion string `json:"-"`
	Bytes            int64  `json:"bytes"`
	Code             string `json:"code,omitempty"`
	Message          string `json:"message,omitempty"`
	Unknown          bool   `json:"unknown,omitempty"`
}

// ValidAssetFile selects exactly one explicit transport and one absolute path.
func ValidAssetFile(name, agent string, connection idgen.ID) bool {
	return validCopyLocation(name, false, false) && validCopyAsset(agent, connection)
}
