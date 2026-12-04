package dbworkspace

import "regexp"

var oracleServiceName = regexp.MustCompile(`^[A-Za-z0-9_.$#-]{1,128}$`)

func validEngineInput(in Input) bool {
	if in.Engine == "oracle" {
		// Thick remains unavailable until its transport/session adapters are
		// complete. The legacy client field is reserved; never fall back to Thin.
		return (in.OracleMode == "" || in.OracleMode == "thin") && in.OracleClient == "" && oracleServiceName.MatchString(in.Database)
	}
	return (in.Engine == "postgres" || isMySQL(in.Engine)) && in.OracleMode == "" && in.OracleClient == ""
}
