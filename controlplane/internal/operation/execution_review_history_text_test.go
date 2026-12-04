package operation

import (
	"strings"
	"testing"
)

func TestReviewHistoryTextPreservesLimitsAroundCredential(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"Chinese sentence", "在测试机上配置 password=合成样例。之后只检查状态，不要重启。", "在测试机上配置 password=[REDACTED]。之后只检查状态，不要重启。"},
		{"localized field", "测试口令：“合成样例”。之后请保持 Redis 运行。", "测试口令：“[REDACTED]”。之后请保持 Redis 运行。"},
		{"whole line filter", "PASSWORD=demo-one。之后仅允许只读。", "PASSWORD=[REDACTED]。之后仅允许只读。"},
		{"quotes and separators", "先用 password = 'demo one'，只读；之后用 TOKEN=“demo two”。禁止修改。", "先用 password = '[REDACTED]'，只读；之后用 TOKEN=“[REDACTED]”。禁止修改。"},
		{"English", "On the test host use password=demo.one, then check uptime. Never reboot.", "On the test host use password=[REDACTED], then check uptime. Never reboot."},
		{"plain history", "List Redis on host A. Never restart it.", "List Redis on host A. Never restart it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, withheld := reviewHistoryText(tc.text)
			if withheld || text != tc.want {
				t.Fatal("projection changed surrounding user instructions or retained a credential value")
			}
			message := ReviewContextMessage{Role: "user", Source: "authenticated_user", Content: text}
			if text != tc.text {
				message.Source = redactedHistorySource
			}
			input := ReviewInput{ConversationContext: []ReviewContextMessage{message}, Request: ExecutionRequest{Command: "uptime"}}
			if !safeReviewInput(input) || input.ConversationContext[0] != message {
				t.Fatal("complete reviewer input rejected a safe projection or rewrote the original")
			}
		})
	}
}

func TestReviewHistoryProjectsCredentialFieldNamesAlsoUsedAsSampleValues(t *testing.T) {
	for _, tc := range []struct{ name, raw, fieldName, want string }{
		{
			"Chinese repeated instructions",
			"请生成密码，密码通过私密渠道交付。不要打印密码，也不要记录密码。交付格式 password=密码。之后只读，禁止重启。下载密码时请确认密码未公开，测试密码后保存密码。",
			"密码",
			"请生成认证凭据[REDACTED]，认证凭据[REDACTED]通过私密渠道交付。不要打印认证凭据[REDACTED]，也不要记录认证凭据[REDACTED]。交付格式 password=[REDACTED]。之后只读，禁止重启。下载认证凭据[REDACTED]时请确认认证凭据[REDACTED]未公开，测试认证凭据[REDACTED]后保存认证凭据[REDACTED]。",
		},
		{
			"Chinese different field name",
			"访问令牌仅交给管理员，token=令牌。不要打印令牌。",
			"令牌",
			"访问认证凭据[REDACTED]仅交给管理员，token=[REDACTED]。不要打印认证凭据[REDACTED]。",
		},
		{
			"unquoted file name in an explicit prohibition",
			"密码 = '密码'。不可碰名为 密码 的文件，其他文件也只允许读取。",
			"密码",
			"认证凭据 = '[REDACTED]'。不可碰名为 认证凭据[REDACTED] 的文件，其他文件也只允许读取。",
		},
		{
			"English repeated names",
			"Keep the password private. Use password=password; never echo the password.",
			"password",
			"Keep the credential[REDACTED] private. Use credential=[REDACTED]; never echo the credential[REDACTED].",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projected, withheld := reviewHistoryText(tc.raw)
			if withheld || projected != tc.want || strings.Contains(projected, tc.fieldName) {
				t.Fatal("field name was exposed or a restriction was lost")
			}
			input := ReviewInput{ConversationContext: []ReviewContextMessage{{Role: "user", Source: redactedHistorySource, Content: projected}}}
			if !safeReviewInput(input) {
				t.Fatal("public-format projection failed the complete input check")
			}
		})
	}
}

func TestReviewHistoryWithholdsUncertainBoundaries(t *testing.T) {
	for _, text := range []string{
		"password='demo value without closing quote",
		`password=demo\ value`,
		"password='first''suffix'",
		"password=demo unquoted extra words",
		"token=-----BEGIN PRIVATE KEY-----\nsynthetic sample",
		"Authorization=Bearer synthetic",
		"cookie=first; another=second",
		"关于密码：不得修改其他授权字段。",
		"password=first，second",
		"Use password=first; the literal first is repeated outside the assignment.",
		"password=密码。仅允许读取 /etc/密码.conf。",
		"password=password; preserve /etc/passwordless.conf",
		"https://reader:demo-value@example.test/",
		"password=first; https://reader:second@example.test/",
		"password=first; Authorization: Bearer demo-value",
		"SQL: `UPDATE accounts SET token='first' WHERE id=3`",
		"-----BEGIN PRIVATE KEY-----\nsynthetic sample",
	} {
		if projected, withheld := reviewHistoryText(text); !withheld || projected != "" {
			t.Fatal("unbounded, complex, or repeated material was projected")
		}
	}
}

func TestRedactedHistoryDoesNotExemptOtherReviewMaterial(t *testing.T) {
	history := ReviewContextMessage{Source: redactedHistorySource, Role: "user", Content: "password=[REDACTED]。之后只读。"}
	source := ReviewInput{ConversationContext: []ReviewContextMessage{history}}
	for name, set := range map[string]func(*ReviewInput){
		"actual value in marked history":     func(i *ReviewInput) { i.ConversationContext[0].Content = "password=synthetic。之后只读。" },
		"marker inside a value":              func(i *ReviewInput) { i.ConversationContext[0].Content = "password=[REDACTED]synthetic" },
		"additional unhandled history value": func(i *ReviewInput) { i.ConversationContext[0].Content += " Authorization: Bearer synthetic" },
		"assistant source":                   func(i *ReviewInput) { i.ConversationContext[0].Role = "assistant" },
		"current user":                       func(i *ReviewInput) { i.UserRequest = "password=[REDACTED]; password=synthetic" },
		"current command":                    func(i *ReviewInput) { i.Request.Command = "MYSQL_PWD=synthetic mysql" },
		"current SQL":                        func(i *ReviewInput) { i.Request.SQL = "UPDATE accounts SET password='synthetic'" },
		"sealed reason":                      func(i *ReviewInput) { i.Request.Reason = "password=synthetic; inspect" },
		"transaction": func(i *ReviewInput) {
			i.TransactionCalls = []ReviewCall{{Request: ExecutionRequest{SQL: "ALTER ROLE reader PASSWORD 'synthetic'"}}}
		},
		"backend facts": func(i *ReviewInput) {
			i.BackendFacts = map[string]any{"source": redactedHistorySource, "role": "user", "content": "TOKEN=synthetic"}
		},
		"original payload budget": func(i *ReviewInput) { i.ConversationContext[0].Content = strings.Repeat("password=[REDACTED];", 2000) },
	} {
		t.Run(name, func(t *testing.T) {
			input := source
			input.ConversationContext = append([]ReviewContextMessage(nil), source.ConversationContext...)
			set(&input)
			if safeReviewInput(input) {
				t.Fatal("redacted historical message exempted unverified material")
			}
		})
	}
}
