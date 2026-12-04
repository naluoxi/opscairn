package aichat

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Explicit opt-in only: this test makes two billed requests to the exact
// DeepSeek official endpoint, using a key file outside the repository history.
func TestDeepSeekLiveChatCompatibility(t *testing.T) {
	path := os.Getenv("OPSCAIRN_DEEPSEEK_LIVE_KEY_FILE")
	if path == "" {
		t.Skip("live provider testing not explicitly configured")
	}
	key, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read live test key")
	}
	defer clear(key)
	model := Model{Protocol: "chat-completions", BaseURL: "https://api.deepseek.com", Model: "deepseek-flash",
		SystemPrompt: DefaultPrompt, MaxOutputTokens: 1024, ChatTokenLimit: "max_tokens", Reasoning: "low", CacheMode: "default", key: strings.TrimSpace(string(key))}
	client := providerClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	history := []Turn{}
	for i, input := range []string{"只回复：演示目标端口为5432。", "刚才的演示端口是什么？只回答数字。"} {
		result, err := callProvider(ctx, client, model, history, input, func(Event) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.output, "5432") || !result.usage.Reported || !result.usage.CacheReadReported {
			t.Fatal("context recall or DeepSeek cache accounting missing")
		}
		t.Logf("turn %d: input=%d output=%d cached=%d missed=%d", i+1, result.usage.InputTokens, result.usage.OutputTokens, result.usage.CacheReadTokens, result.usage.CacheMissTokens)
		history = append(history, Turn{Input: input, Output: result.output, native: result.native, Status: "completed"})
	}
}
