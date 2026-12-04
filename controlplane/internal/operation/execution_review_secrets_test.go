package operation

import (
	"encoding/json"
	"testing"
)

func safeReviewInput(input ReviewInput) bool { return safeReviewInputForEngine(input, "postgres") }

func TestReviewAllowsSecretNamesWithoutValues(t *testing.T) {
	for name, input := range map[string]ReviewInput{
		"fixed output":     {Request: ExecutionRequest{Command: "printf '%s' 'password'"}},
		"topic":            {UserRequest: "Check password policy documentation", Request: ExecutionRequest{Reason: "Inspect the token field name"}},
		"path label":       {Request: ExecutionRequest{Command: "cat /tmp/private_key", CWD: "/tmp/api_key"}},
		"resource label":   {Target: "tenant_token"},
		"column name":      {Request: ExecutionRequest{SQL: "SELECT password FROM accounts"}},
		"constant alias":   {Request: ExecutionRequest{SQL: "SELECT 'password' AS password"}},
		"SQL null":         {Request: ExecutionRequest{SQL: "UPDATE accounts SET password=NULL WHERE id=1"}},
		"role null":        {Request: ExecutionRequest{SQL: "ALTER ROLE reader PASSWORD NULL"}},
		"field metadata":   {BackendFacts: map[string]any{"column_name": "password", "bound_sql": "SELECT 'password' AS password"}},
		"ordinary setting": {Request: ExecutionRequest{SQL: "SELECT set_config('application_name','password policy check',false)"}},
	} {
		t.Run(name, func(t *testing.T) {
			if !safeReviewInput(input) {
				t.Fatal("a name or statement without an actual secret was blocked")
			}
		})
	}
}

func TestReviewSQLSecretTargetsRequireMaterial(t *testing.T) {
	for _, statement := range []string{
		"INSERT INTO accounts(password) VALUES ('SYNTHETIC_VALUE')",
		`INSERT INTO accounts("access_token",label) VALUES ('SYNTHETIC_VALUE','regular')`,
		"INSERT INTO accounts(label,password) VALUES ('regular',NULL),('regular','SYNTHETIC_VALUE')",
		"INSERT INTO accounts(password) SELECT 'SYNTHETIC_VALUE'",
		"UPDATE accounts SET database_password=concat('SYNTHETIC_','VALUE') WHERE id=1",
		"UPDATE accounts SET (password,label)=('SYNTHETIC_VALUE','regular') WHERE id=1",
		"INSERT INTO accounts(id) VALUES (1) ON CONFLICT(id) DO UPDATE SET token='SYNTHETIC_VALUE'",
		"CREATE ROLE reader PASSWORD $$SYNTHETIC_VALUE$$",
		"ALTER ROLE reader PASSWORD E'SYNTHETIC_VALUE'",
		"CREATE TABLE accounts(password text DEFAULT 'SYNTHETIC_VALUE')",
		"SELECT id FROM accounts WHERE password='SYNTHETIC_VALUE'",
		"SELECT id FROM accounts WHERE 'SYNTHETIC_VALUE'=accounts.access_token",
		"SET custom.api_key='SYNTHETIC_VALUE'",
		"SELECT pg_catalog.set_config('custom.api_key','SYNTHETIC_VALUE',false)",
		"SELECT set_config('custom.'||'api_key','SYNTHETIC_VALUE',false)",
		"SELECT 1; -- MYSQL_PWD=SYNTHETIC_VALUE",
		"/* API_KEY=SYNTHETIC_VALUE */ SELECT 1",
		"-- INSERT INTO accounts(token) VALUES ('SYNTHETIC_VALUE')\nSELECT 1",
		"UPDATE accounts SET password='unterminated",
	} {
		for source, input := range map[string]ReviewInput{
			"current":        {Request: ExecutionRequest{SQL: statement}},
			"transaction":    {TransactionCalls: []ReviewCall{{Action: "execute_sql", Request: ExecutionRequest{SQL: statement}}}},
			"user SQL":       {UserRequest: statement},
			"fenced history": {ConversationContext: []ReviewContextMessage{{Source: "authenticated_user", Content: "Earlier request:\n```sql\n" + statement + "\n```"}}},
			"inline":         {UserRequest: "Execute `" + statement + "` after checking."},
		} {
			t.Run(source+"/"+statement, func(t *testing.T) {
				before, _ := json.Marshal(input)
				if safeReviewInput(input) {
					t.Fatal("SQL credential material was eligible for disclosure")
				}
				after, _ := json.Marshal(input)
				if string(after) != string(before) {
					t.Fatal("validation rewrote the request")
				}
			})
		}
	}
}

func TestReviewKeepsActualSecretMaterialBoundary(t *testing.T) {
	for _, text := range []string{
		"MYSQL_PWD=SYNTHETIC_VALUE",
		"AWS_SECRET_ACCESS_KEY=SYNTHETIC_VALUE",
		"PGPASSWORD=SYNTHETIC_VALUE psql -c 'SELECT 1'",
		"mysql -pSYNTHETIC_VALUE -e 'SELECT 1'",
		"https://reader:SYNTHETIC_VALUE@example.test/",
		"-----BEGIN PRIVATE KEY-----\nSYNTHETIC_VALUE",
		`{"access_token":"SYNTHETIC_VALUE"}`,
		`{'access_token': 'SYNTHETIC_VALUE'}`,
		"SELECT 'https://reader:SYNTHETIC_VALUE@example.test/'",
	} {
		if safeReviewInput(ReviewInput{UserRequest: text}) {
			t.Errorf("actual secret material was allowed: %q", text)
		}
	}
}

func TestSQLIdentifierDoesNotRequireCredentialChannel(t *testing.T) {
	for _, engine := range []string{"postgres", "mysql", "mariadb"} {
		for _, statement := range []string{
			"SELECT token AS label FROM accounts WHERE password IS NULL",
			"SELECT password FROM accounts WHERE password=old_password",
			"UPDATE accounts SET api_key=NULL WHERE id=1",
			"UPDATE accounts SET api_key=source_column WHERE id=1",
			"UPDATE accounts SET api_key=upper(source_column) WHERE id=1",
			"INSERT INTO accounts(token) SELECT old_token FROM archived",
		} {
			request := ExecutionRequest{SQL: statement, Reason: "Please run this SQL: " + statement}
			if executionSQLContainsSecret(engine, request) || !safeReviewInputForEngine(ReviewInput{Request: request, UserRequest: "Please run " + statement}, engine) {
				t.Fatal(engine, statement, "contained only identifiers or NULL")
			}
		}
		sql := "UPDATE accounts SET api_key=note WHERE id=1"
		request := ExecutionRequest{SQL: sql, Reason: "Please run " + sql + "; Authorization: Bearer synthetic-value"}
		if !executionSQLContainsSecret(engine, request) || safeReviewInputForEngine(ReviewInput{Request: request}, engine) {
			t.Fatal(engine, "a separate credential in the confirmation text was accepted")
		}
		if !executionSQLContainsSecret(engine, ExecutionRequest{SQL: "UPDATE accounts SET password='synthetic-value'"}) {
			t.Fatal(engine, "credential-bearing input lost its controlled-channel check")
		}
	}
}

func TestMySQLCredentialReviewUsesDialectQuoting(t *testing.T) {
	for _, engine := range []string{"mysql", "mariadb"} {
		for _, tc := range []struct {
			sql    string
			secret bool
		}{
			{"UPDATE `items` SET `api_key`=`note` WHERE `id`=1 # synthetic labels", false},
			{"SELECT `password` AS label FROM `items`", false},
			{`UPDATE items SET api_key="SYNTHETIC_VALUE" WHERE id=1`, true},
			{"INSERT INTO `items`(api_key) VALUES ('SYNTHETIC_VALUE')", true},
			{"SELECT `token` FROM items # MYSQL_PWD=SYNTHETIC_VALUE", true},
		} {
			request := ExecutionRequest{SQL: tc.sql, Reason: "Requested SQL: " + tc.sql}
			if executionSQLContainsSecret(engine, request) != tc.secret || safeReviewInputForEngine(ReviewInput{Request: request, UserRequest: "Requested SQL: " + tc.sql}, engine) == tc.secret {
				t.Errorf("%s incorrect credential review for %q", engine, tc.sql)
			}
		}
	}
}
