package aichat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

var errContextOverflow = fmt.Errorf("%w: context window exceeded", ErrRemote)

// Match structured admission errors only. Do not retry generic 400/413,
// quota, output-limit, or transport failures.
func contextOverflow(data []byte) bool {
	type detail struct{ Code, Type, Message string }
	var body struct {
		Error      detail
		Response   struct{ Error detail }
		Code, Type string
	}
	if json.Unmarshal(data, &body) != nil {
		return false
	}
	for _, e := range []detail{body.Error, body.Response.Error, {Code: body.Code, Type: body.Type}} {
		for _, code := range []string{e.Code, e.Type} {
			switch code {
			case "context_length_exceeded", "context_window_exceeded", "prompt_too_long":
				return true
			}
		}
		if e.Type == "invalid_request_error" && strings.HasPrefix(strings.ToLower(e.Message), "prompt is too long:") {
			return true
		}
	}
	return false
}

var errStreamDone = errors.New("provider stream complete")

// These Claude families document summarized thinking on the official Messages API.
var summarizedClaude = regexp.MustCompile(`^claude-((opus|sonnet|haiku)-(4|5)(-|$)|(fable|mythos)-5(-|$)|mythos-preview$)`)

func publishesClaudeSummary(model Model, opt requestOptions) bool {
	return opt.visibleSummary && model.Reasoning != "none" && model.BaseURL == "https://api.anthropic.com/v1" &&
		summarizedClaude.MatchString(model.Model)
}

const maxResponseBytes = 8 * 1024 * 1024

// Byte budgets protect memory/transport; they scale with configured output and
// are separate from the vendor's token capability.
func outputByteLimit(model Model) int {
	limit := int64(model.MaxOutputTokens) * 24
	if limit < 2*1024*1024 {
		limit = 2 * 1024 * 1024
	}
	if limit > 64*1024*1024 {
		limit = 64 * 1024 * 1024
	}
	return int(limit)
}

func providerClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
		},
		// Never send credentials to a redirected endpoint.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func turnPolicyPrompt(mode operation.Mode) string {
	var label string
	switch mode {
	case operation.RequestApproval:
		label = "请求批准"
	case operation.ApproveForMe:
		label = "帮我批准"
	case operation.FullAccess:
		label = "完全访问权限"
	}
	return "Platform execution mode for this turn: " + string(mode) + ". Its name in the Chinese interface is " + label + ". This controls approval routing. Work only within the task the user requested."
}

func appendTurnPolicy(items []json.RawMessage, mode operation.Mode) []json.RawMessage {
	if mode == "" {
		return items
	}
	message, _ := json.Marshal(map[string]any{"role": "developer", "content": turnPolicyPrompt(mode)})
	return append(items, message)
}

// Keep completed source turns inside one historical record. Messages APIs can
// merge consecutive user messages, making an old one-turn instruction look current.
func checkpointMessage(protocol string, history []Turn) (json.RawMessage, int) {
	var text strings.Builder
	text.WriteString(contextSummaryNotice + "\n" + history[0].Output)
	var blocks []any
	count := 1
	for count < len(history) && len(history[count].recentTranscript) > 0 {
		if count == 1 {
			text.WriteString("\n\nRecent completed conversation (quoted historical messages in order):\n")
		}
		turn := history[count]
		text.Write(turn.recentTranscript)
		text.WriteByte('\n')
		if len(turn.Images) > 0 {
			blocks = append(blocks, userContentBlocks(protocol, text.String(), turn.Images)...)
			text.Reset()
		}
		count++
	}
	if count > 1 {
		text.WriteString("End of historical record.")
	}
	var content any = text.String()
	if len(blocks) > 0 {
		content = append(blocks, userContentBlocks(protocol, text.String(), nil)...)
	}
	message, _ := json.Marshal(map[string]any{"role": "user", "content": content})
	return message, count
}

func explicitCacheBreakpoints(protocol, mode string) bool {
	return protocol == "responses" && mode == "responses-explicit"
}

// Mark up to three questions alongside implicit caching. Keep the
// same content representation when a turn ages out of that sliding window.
func responseContent(model Model, text string, images []Image, refs []WorkspaceReference, mark bool) any {
	content := userContent(model.Protocol, text, images, refs)
	if !explicitCacheBreakpoints(model.Protocol, model.CacheMode) {
		return content
	}
	blocks, ok := content.([]any)
	if !ok {
		blocks = userContentBlocks(model.Protocol, text, nil)
	}
	if len(blocks) == 0 {
		return content
	}
	if mark {
		for i := len(blocks) - 1; i >= 0; i-- {
			block := blocks[i].(map[string]any)
			if block["type"] == "input_text" {
				block["prompt_cache_breakpoint"] = map[string]string{"mode": "explicit"}
				break
			}
		}
	}
	return blocks
}

// buildRequest appends completed native history or explicit portable facts. It does not rewrite old
// messages, add timestamps, preload resources or pad prompts to a cache threshold.
func buildRequest(model Model, history []Turn, input string, options ...requestOptions) (string, map[string]any, error) {
	body := map[string]any{"model": model.Model, "stream": true}
	prompt := model.SystemPrompt
	opt := requestOptions{}
	if len(options) > 0 {
		opt = options[0]
	}
	if opt.promptCacheKey != "" && (model.Protocol == "responses" || model.Protocol == "chat-completions") {
		body["prompt_cache_key"] = opt.promptCacheKey
	}
	var checkpoint []json.RawMessage
	var personalMemory []json.RawMessage
	if opt.personalMemory != "" {
		message, _ := json.Marshal(map[string]string{"role": "user", "content": opt.personalMemory})
		personalMemory = []json.RawMessage{message}
	}
	if len(history) > 0 && history[0].ID == 0 && history[0].Input == contextSummaryNotice {
		// The generated record is conversation data. The system prompt already
		// carries the same fixed guidance as a turn without a checkpoint.
		message, count := checkpointMessage(model.Protocol, history)
		checkpoint = []json.RawMessage{message}
		history = history[count:]
	}
	if opt.resuming {
		prompt += "\n\n" + compactionResumePrompt
	}
	if opt.executionMode != "" && model.Protocol != "responses" {
		// These protocols use a single initial system message or system field.
		prompt += "\n\n" + turnPolicyPrompt(opt.executionMode)
	}
	defer func() { appendProviderItems(model.Protocol, body, opt) }()
	switch model.Protocol {
	case "responses":
		items := []json.RawMessage{}
		system, _ := json.Marshal(map[string]any{"role": "system", "content": prompt})
		items = append(items, system)
		items = append(items, personalMemory...)
		items = append(items, checkpoint...)
		for index, turn := range history {
			items = appendTurnPolicy(items, turn.ExecutionMode)
			user, _ := json.Marshal(map[string]any{"role": "user", "content": responseContent(model, historyInput(turn), turn.Images, turn.References, index >= len(history)-2)})
			items = append(items, user)
			output, err := historyItems(model.Protocol, turn.native)
			if err != nil {
				return "", nil, ErrIncomplete
			}
			items = providerItems(model.Protocol, items, output)
		}
		items = appendTurnPolicy(items, opt.executionMode)
		user, _ := json.Marshal(map[string]any{"role": "user", "content": responseContent(model, input, opt.images, opt.references, true)})
		items = append(items, user)
		body["input"] = items
		body["store"] = false
		if explicitCacheBreakpoints(model.Protocol, model.CacheMode) || model.PromptCacheTTL != "" {
			opts := map[string]string{"mode": "implicit"}
			if model.PromptCacheTTL != "" {
				opts["ttl"] = model.PromptCacheTTL
			}
			body["prompt_cache_options"] = opts
		}
		body["include"] = []string{"reasoning.encrypted_content"}
		body["max_output_tokens"] = model.MaxOutputTokens
		reasoning := map[string]any{}
		if model.Reasoning != "" {
			reasoning["effort"] = reasoningValue(model)
		}
		if opt.visibleSummary && model.BaseURL == "https://api.openai.com/v1" && model.Reasoning != "none" {
			reasoning["summary"] = "concise"
		}
		if len(reasoning) > 0 {
			body["reasoning"] = reasoning
		}
		return "/responses", body, nil
	case "chat-completions":
		messages := []json.RawMessage{}
		system, _ := json.Marshal(map[string]any{"role": "system", "content": prompt})
		messages = append(messages, system)
		messages = append(messages, personalMemory...)
		messages = append(messages, checkpoint...)
		for _, turn := range history {
			user, _ := json.Marshal(map[string]any{"role": "user", "content": userContent(model.Protocol, historyInput(turn), turn.Images, turn.References)})
			messages = append(messages, user)
			items, err := historyItems(model.Protocol, turn.native)
			if err != nil {
				return "", nil, err
			}
			messages = providerItems(model.Protocol, messages, items)
		}
		user, _ := json.Marshal(map[string]any{"role": "user", "content": userContent(model.Protocol, input, opt.images, opt.references)})
		messages = append(messages, user)
		body["messages"] = messages
		limitField := model.ChatTokenLimit
		if limitField == "" {
			limitField = "max_completion_tokens"
		}
		body[limitField] = model.MaxOutputTokens
		body["stream_options"] = map[string]any{"include_usage": true}
		if model.Reasoning != "" {
			body["reasoning_effort"] = reasoningValue(model)
		}
		return "/chat/completions", body, nil
	case "anthropic":
		messages := append(personalMemory, checkpoint...)
		for _, turn := range history {
			user, _ := json.Marshal(map[string]any{"role": "user", "content": userContent(model.Protocol, historyInput(turn), turn.Images, turn.References)})
			messages = append(messages, user)
			items, err := historyItems(model.Protocol, turn.native)
			if err != nil {
				return "", nil, err
			}
			messages = providerItems(model.Protocol, messages, items)
		}
		user, _ := json.Marshal(map[string]any{"role": "user", "content": userContent(model.Protocol, input, opt.images, opt.references)})
		messages = append(messages, user)
		body["system"] = prompt
		body["messages"] = messages
		body["max_tokens"] = model.MaxOutputTokens
		if model.Reasoning == "none" {
			body["thinking"] = map[string]any{"type": "disabled"}
		} else if model.Reasoning == "adaptive" || (model.Reasoning != "" && model.ThinkingBudget == 0) {
			body["thinking"] = map[string]any{"type": "adaptive"}
			if model.Reasoning != "adaptive" {
				body["output_config"] = map[string]any{"effort": model.Reasoning}
			}
		} else if model.ThinkingBudget > 0 {
			body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": model.ThinkingBudget}
		}
		if thinking, ok := body["thinking"].(map[string]any); ok && publishesClaudeSummary(model, opt) {
			thinking["display"] = "summarized"
		}
		if model.CacheMode == "anthropic-auto" {
			body["cache_control"] = map[string]any{"type": "ephemeral"}
		}
		return "/messages", body, nil
	}
	return "", nil, ErrInvalid
}

type providerResult struct {
	output    string
	reasoning string
	native    json.RawMessage
	usage     Usage
	calls     []aitools.Call

	nativeThinkingBytes int
}

func callProvider(ctx context.Context, client *http.Client, model Model, history []Turn, input string, emit func(Event) error, options ...requestOptions) (measured providerResult, callErr error) {
	started := time.Now()
	defer func() { measured.usage.ModelDurationMS = idgen.Long(max(1, time.Since(started).Milliseconds())) }()
	suffix, payload, err := buildRequest(model, history, input, options...)
	if err != nil {
		return providerResult{}, err
	}
	client, closeIdle, err := model.route.Client(client)
	if err != nil {
		return providerResult{}, err
	}
	defer closeIdle()
	var opt requestOptions
	if len(options) > 0 {
		opt = options[0]
	}
	finish := opt.startTrace(model, payload)
	defer func() { finish(measured.usage, callErr) }()
	res, err := postProvider(ctx, client, model, suffix, payload)
	if err != nil {
		return providerResult{}, err
	}
	// Only retry an admission rejection specifically identifying the optional
	// summary parameter. Never replay a stream or an ambiguous transport error.
	if reasoning, ok := payload["reasoning"].(map[string]any); ok && reasoning["summary"] != nil && res.StatusCode == http.StatusBadRequest {
		var rejection struct{ Error struct{ Param string } }
		data, _ := io.ReadAll(io.LimitReader(res.Body, 65536))
		if contextOverflow(data) {
			res.Body.Close()
			return providerResult{}, errContextOverflow
		}
		decodeErr := json.Unmarshal(data, &rejection)
		summaryParameter := rejection.Error.Param == "reasoning.summary" || (rejection.Error.Param == "reasoning" && len(reasoning) == 1)
		if decodeErr == nil && summaryParameter {
			res.Body.Close()
			delete(reasoning, "summary")
			if len(reasoning) == 0 {
				delete(payload, "reasoning")
			}
			finish(Usage{}, ErrRemote)
			finish = opt.startTrace(model, payload)
			res, err = postProvider(ctx, client, model, suffix, payload)
			if err != nil {
				return providerResult{}, err
			}
		}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == 400 || res.StatusCode == 413 || res.StatusCode == 422 {
			data, _ := io.ReadAll(io.LimitReader(res.Body, 65536))
			if contextOverflow(data) {
				return providerResult{}, errContextOverflow
			}
		}
		return providerResult{}, fmt.Errorf("%w（HTTP %d）", ErrRemote, res.StatusCode)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return providerResult{}, ErrIncomplete
	}
	collector := streamCollector{
		maxBytes:         outputByteLimit(model),
		protocol:         model.Protocol,
		emit:             emit,
		blocks:           map[int]map[string]json.RawMessage{},
		chatCalls:        map[int]*chatCallDelta{},
		anthropicSummary: publishesClaudeSummary(model, opt),
		allowTools:       len(opt.definitions) > 0,
	}
	if opt.visibleSummary && model.Reasoning != "none" &&
		(model.BaseURL == "https://api.deepseek.com" || model.BaseURL == "https://api.deepseek.com/v1") &&
		(model.Model == "deepseek-flash" || model.Model == "deepseek-v4-pro") &&
		(model.Protocol == "responses" || model.Protocol == "chat-completions") {
		collector.deepseek = &deepseekThinking{}
		defer func() {
			if endErr := collector.endThinking(); callErr == nil {
				callErr = endErr
			}
		}()
	}
	err = readSSE(res.Body, func(data []byte) error {
		if err := collector.accept(data); err != nil {
			return err
		}
		if collector.complete {
			return errStreamDone
		}
		return nil
	}, int64(outputByteLimit(model))*8, int64(outputByteLimit(model))*2)
	if errors.Is(err, errStreamDone) {
		err = nil
	}
	if collector.complete {
		collector.usage.cacheFinal = true
		collector.usage.contextFinal = true
	}
	result := collector.result()
	if err != nil {
		return result, err
	}
	if !collector.complete {
		return result, ErrIncomplete
	}
	if len(result.native) > outputByteLimit(model)*2 {
		return result, ErrLimit
	}
	if err := collector.finalize(); err != nil {
		// A completed-only payload may deliver a public summary before a later
		// item fails validation. Retain the prefix already sent to the browser.
		if model.Protocol == "responses" {
			result.reasoning = collector.reasoning.String()
		}
		return result, err
	}
	canonical := collector.result()
	// Some compatible endpoints emit only the completed answer or omit its last delta.
	suffixText, ok := strings.CutPrefix(canonical.output, result.output)
	if !ok {
		return result, ErrIncomplete
	}
	if suffixText != "" {
		if err := emit(Event{Type: "text", Text: suffixText}); err != nil {
			return result, err
		}
	}
	result = canonical
	if result.usage.Reported {
		result.usage.ContextTokens = result.usage.InputTokens + result.usage.OutputTokens
		if !result.usage.InputIncludesCache {
			result.usage.ContextTokens += result.usage.CacheReadTokens + result.usage.CacheWriteTokens
		}
	} else {
		result.usage.ContextTokens = estimateContext(model, history, input, opt) + (len(result.output)+len(result.reasoning)+result.nativeThinkingBytes+3)/4
		result.usage.ContextEstimated = true
	}
	return result, nil
}

func postProvider(ctx context.Context, client *http.Client, model Model, suffix string, payload map[string]any) (*http.Response, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, "POST", model.BaseURL+suffix, bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if model.Protocol == "anthropic" {
		req.Header.Set("anthropic-version", "2023-06-01")
		if model.key != "" {
			req.Header.Set("x-api-key", model.key)
		}
	} else if model.key != "" {
		req.Header.Set("Authorization", "Bearer "+model.key)
	}
	res, err := client.Do(req)
	if model.route.Configured() {
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, outboundproxy.ErrRoute
		}
		if res.StatusCode == http.StatusProxyAuthRequired {
			res.Body.Close()
			return nil, outboundproxy.ErrRoute
		}
	}
	if err != nil {
		// Do not return URL errors: custom URLs can include sensitive information.
		return nil, ErrRemote
	}
	return res, nil
}

// readSSE handles fragmented transport, multiline data, comments and EOF without
// a final blank line. Bounds apply to the entire response, not only each event.
func readSSE(reader io.Reader, accept func([]byte) error, limits ...int64) error {
	total, event := int64(maxResponseBytes), int64(2*1024*1024)
	if len(limits) == 2 {
		total, event = limits[0], limits[1]
	}
	limited := &io.LimitedReader{R: reader, N: total + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), int(event))
	var data []byte
	flush := func() error {
		if len(data) == 0 {
			return nil
		}
		current := bytes.TrimSuffix(data, []byte{'\n'})
		data = nil
		return accept(current)
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
		} else if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			data = append(data, value...)
			data = append(data, '\n')
			if int64(len(data)) > event {
				return ErrLimit
			}
		}
	}
	if limited.N <= 0 {
		return ErrLimit
	}
	if scanner.Err() != nil {
		return ErrIncomplete
	}
	return flush()
}

type chatCallDelta struct {
	ID        string
	Name      string
	Arguments string
}

type completedReasoningItem struct {
	id  string
	raw json.RawMessage
}

type responseTextPart struct {
	text strings.Builder
	done bool
}

type responseTextParts map[[2]int]*responseTextPart

type streamCollector struct {
	responseItemStarted bool
	summaryParts        responseTextParts
	maxBytes            int
	protocol            string
	output              strings.Builder
	reasoning           strings.Builder
	blocks              map[int]map[string]json.RawMessage
	blockCount          int
	completedReasoning  map[int]completedReasoningItem
	native              json.RawMessage
	usage               Usage
	complete            bool
	stopped             bool
	finish              string
	allowTools          bool
	calls               []aitools.Call
	chatCalls           map[int]*chatCallDelta
	emit                func(Event) error

	chatReasoning       strings.Builder
	nativeThinkingBytes int
	anthropicSummary    bool
	deepseek            *deepseekThinking
}

// A part may arrive as deltas, then multiple copies of the same complete text.
func (parts *responseTextParts) accept(output, index int, value string, done bool, consume func(string, bool) error) error {
	if output < 0 || index < 0 {
		return ErrIncomplete
	}
	if *parts == nil {
		*parts = make(responseTextParts)
	}
	key := [2]int{output, index}
	part := (*parts)[key]
	if part == nil {
		if len(*parts) >= 4096 {
			return ErrLimit
		}
		part = &responseTextPart{}
		(*parts)[key] = part
	}
	if part.done {
		if done && part.text.String() == value {
			return nil
		}
		return ErrIncomplete
	}
	if done {
		if !strings.HasPrefix(value, part.text.String()) {
			return ErrIncomplete
		}
		value = value[part.text.Len():]
	}
	if err := consume(value, done && (part.text.Len() > 0 || value != "")); err != nil {
		return err
	}
	part.text.WriteString(value)
	part.done = done
	return nil
}

func (s *streamCollector) summaryPart(output, index int, value string, done bool) error {
	return s.summaryParts.accept(output, index, value, done, func(suffix string, completed bool) error {
		state := "streaming"
		if done {
			state = "done"
		}
		if err := s.appendEvent(Event{Type: "reasoning", Text: suffix, SummaryState: state}); err != nil {
			return err
		}
		if completed {
			return s.emit(Event{Type: "summary_done", SummaryState: "done"})
		}
		return nil
	})
}

func (s *streamCollector) append(kind, value string) error {
	return s.appendEvent(Event{Type: kind, Text: value})
}

func (s *streamCollector) appendEvent(event Event) error {
	if event.Text == "" {
		return nil
	}
	if s.output.Len()+s.reasoning.Len()+s.nativeThinkingBytes+len(event.Text) > s.byteLimit() {
		return ErrLimit
	}
	if event.Type == "text" {
		s.output.WriteString(event.Text)
	} else {
		s.reasoning.WriteString(event.Text)
	}
	return s.emit(event)
}

func (s *streamCollector) byteLimit() int {
	if s.maxBytes == 0 {
		return 2 * 1024 * 1024
	}
	return s.maxBytes
}

func (s *streamCollector) result() providerResult {
	return providerResult{
		output:              s.output.String(),
		reasoning:           s.reasoning.String(),
		nativeThinkingBytes: s.nativeThinkingBytes,
		native:              s.native,
		usage:               s.usage,
		calls:               s.calls,
	}
}

func (s *streamCollector) anthropicThinking(index int, text string, done bool) error {
	if s.anthropicSummary {
		return s.summaryPart(index, 0, text, done)
	}
	return s.countNativeThinking(text)
}

func (s *streamCollector) countNativeThinking(text string) error {
	s.nativeThinkingBytes += len(text)
	if s.output.Len()+s.reasoning.Len()+s.nativeThinkingBytes > s.byteLimit() {
		return ErrLimit
	}
	return nil
}

// The aggregate response can contain a different representation of an opaque
// reasoning item. Replay the final stream item in its original output slot.
func (s *streamCollector) responseOutput(raw json.RawMessage) (json.RawMessage, error) {
	if len(s.completedReasoning) == 0 {
		return raw, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, ErrIncomplete
	}
	for index, done := range s.completedReasoning {
		var meta struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if index >= len(items) || json.Unmarshal(items[index], &meta) != nil || meta.Type != "reasoning" || meta.ID != done.id {
			return nil, ErrIncomplete
		}
		items[index] = done.raw
	}
	return json.Marshal(items)
}

func (s *streamCollector) accept(data []byte) error {
	if string(data) == "[DONE]" {
		if s.protocol == "chat-completions" && (s.finish == "stop" || (s.allowTools && s.finish == "tool_calls")) {
			s.complete = true
			message := map[string]any{"role": "assistant", "content": s.output.String()}
			if s.chatReasoning.Len() > 0 {
				message["reasoning_content"] = s.chatReasoning.String()
			}
			if s.finish == "tool_calls" {
				toolCalls := []any{}
				for i := 0; i < len(s.chatCalls); i++ {
					call := s.chatCalls[i]
					if call == nil {
						return ErrIncomplete
					}
					invocation := aitools.Call{ID: call.ID, Name: call.Name, Arguments: json.RawMessage(call.Arguments)}
					s.calls = append(s.calls, invocation)
					arguments := call.Arguments
					if aitools.IsRegistrationTool(call.Name) {
						arguments = string(registrationArguments(invocation))
					}
					toolCalls = append(toolCalls, map[string]any{"id": call.ID, "type": "function", "function": map[string]any{"name": call.Name, "arguments": arguments}})
				}
				message["tool_calls"] = toolCalls
			} else if len(s.chatCalls) > 0 {
				return ErrIncomplete
			}
			s.native, _ = json.Marshal(message)
		}
		return nil
	}
	if s.complete {
		return nil
	}
	var event struct {
		Type         string          `json:"type"`
		Delta        json.RawMessage `json:"delta"`
		Item         json.RawMessage `json:"item"`
		SummaryIndex int             `json:"summary_index"`
		ContentIndex int             `json:"content_index"`
		Text         string          `json:"text"`
		Part         struct {
			Type string
			Text string
		} `json:"part"`
		OutputIndex  *int                       `json:"output_index"`
		Index        int                        `json:"index"`
		ContentBlock map[string]json.RawMessage `json:"content_block"`
		Message      struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Response struct {
			Status            string          `json:"status"`
			Output            json.RawMessage `json:"output"`
			Usage             json.RawMessage `json:"usage"`
			IncompleteDetails struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
		} `json:"response"`
		Usage   json.RawMessage `json:"usage"`
		Choices []struct {
			Delta struct {
				Content   string          `json:"content"`
				Reasoning string          `json:"reasoning_content"`
				ToolCalls json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &event) != nil {
		return ErrIncomplete
	}
	if (event.Type == "response.failed" || event.Type == "error" || (s.protocol == "chat-completions" && len(event.Choices) == 0)) && contextOverflow(data) {
		// Tool fragments can arrive without a visible delta. Once generation
		// started, this is no longer an admission failure.
		if s.responseItemStarted || len(s.chatCalls) > 0 || s.blockCount > 0 || s.finish != "" {
			return ErrIncomplete
		}
		return errContextOverflow
	}
	switch s.protocol {
	case "responses":
		outputIndex := 0
		if event.OutputIndex != nil {
			outputIndex = *event.OutputIndex
		}
		switch event.Type {
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			s.responseItemStarted = true
		case "response.output_item.added":
			s.responseItemStarted = true
			var item struct{ Type string }
			if json.Unmarshal(event.Item, &item) != nil {
				return ErrIncomplete
			}
			if err := s.endThinking(); err != nil {
				return err
			}
			if item.Type == "reasoning" {
				return s.emit(Event{Type: "phase", Phase: "reasoning"})
			}
		case "response.reasoning_text.delta":
			if s.deepseek != nil {
				var value string
				if json.Unmarshal(event.Delta, &value) != nil {
					return ErrIncomplete
				}
				return s.thinkingPart(outputIndex, event.ContentIndex, value, false)
			}
		case "response.reasoning_text.done":
			return s.thinkingPart(outputIndex, event.ContentIndex, event.Text, true)
		case "response.content_part.added":
			if s.deepseek != nil && event.Part.Type == "reasoning_text" {
				return s.thinkingPart(outputIndex, event.ContentIndex, event.Part.Text, false)
			}
		case "response.content_part.done":
			if event.Part.Type == "reasoning_text" {
				return s.thinkingPart(outputIndex, event.ContentIndex, event.Part.Text, true)
			}
		case "response.output_text.delta", "response.reasoning_summary_text.delta":
			var value string
			if json.Unmarshal(event.Delta, &value) != nil {
				return ErrIncomplete
			}
			if event.Type == "response.output_text.delta" {
				if err := s.endThinking(); err != nil {
					return err
				}
				return s.append("text", value)
			}
			return s.summaryPart(outputIndex, event.SummaryIndex, value, false)
		case "response.reasoning_summary_text.done":
			return s.summaryPart(outputIndex, event.SummaryIndex, event.Text, true)
		case "response.reasoning_summary_part.added":
			if event.Part.Type == "summary_text" {
				return s.emit(Event{Type: "phase", Phase: "reasoning"})
			}
		case "response.reasoning_summary_part.done":
			if event.Part.Type == "summary_text" {
				return s.summaryPart(outputIndex, event.SummaryIndex, event.Part.Text, true)
			}
		case "response.output_item.done":
			s.responseItemStarted = true
			var item struct {
				Type    string `json:"type"`
				ID      string `json:"id"`
				Content []struct {
					Type string
					Text string
				} `json:"content"`
				Summary []struct {
					Type string
					Text string
				} `json:"summary"`
			}
			if json.Unmarshal(event.Item, &item) != nil {
				return ErrIncomplete
			}
			if item.Type == "reasoning" {
				if event.OutputIndex == nil || *event.OutputIndex < 0 {
					return ErrIncomplete
				}
				if s.completedReasoning == nil {
					s.completedReasoning = make(map[int]completedReasoningItem)
				}
				if _, exists := s.completedReasoning[*event.OutputIndex]; exists {
					return ErrIncomplete
				}
				s.completedReasoning[*event.OutputIndex] = completedReasoningItem{id: item.ID, raw: event.Item}
				for i, part := range item.Content {
					if part.Type == "reasoning_text" {
						if err := s.thinkingPart(outputIndex, i, part.Text, true); err != nil {
							return err
						}
					}
				}
				for i, part := range item.Summary {
					if part.Type == "summary_text" {
						if err := s.summaryPart(outputIndex, i, part.Text, true); err != nil {
							return err
						}
					}
				}
				// Consecutive reasoning items can belong to one model request.
				// The next tool, answer or request establishes the visible boundary.
				return s.endThinking()
			}
		case "response.completed":
			if event.Response.Status != "completed" || !json.Valid(event.Response.Output) {
				return ErrIncomplete
			}
			native, err := s.responseOutput(event.Response.Output)
			if err != nil {
				return err
			}
			s.native = native
			s.usage = openAIUsage(event.Response.Usage, true)
			s.complete = true
		case "response.incomplete", "response.failed":
			if len(event.Response.Usage) > 0 && string(event.Response.Usage) != "null" {
				s.usage = openAIUsage(event.Response.Usage, true)
				s.usage.cacheFinal = true
				s.usage.contextFinal = true
			}
			if event.Type == "response.failed" {
				return ErrRemote
			}
			if event.Response.IncompleteDetails.Reason == "max_output_tokens" {
				return ErrLimit
			}
			return ErrIncomplete
		case "error":
			return ErrRemote
		}
	case "chat-completions":
		if len(event.Usage) > 0 && string(event.Usage) != "null" {
			s.usage = openAIUsage(event.Usage, false)
		}
		for _, choice := range event.Choices {
			if len(choice.Delta.ToolCalls) > 0 && string(choice.Delta.ToolCalls) != "null" {
				if !s.allowTools {
					return ErrIncomplete
				}
				var deltas []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				}
				if json.Unmarshal(choice.Delta.ToolCalls, &deltas) != nil {
					return ErrIncomplete
				}
				for _, delta := range deltas {
					if delta.Index < 0 || (delta.Type != "" && delta.Type != "function") {
						return ErrIncomplete
					}
					if delta.Index >= maxToolCallsPerResponse {
						return &toolCallLimitError{scope: "单次模型响应", limit: maxToolCallsPerResponse}
					}
					call := s.chatCalls[delta.Index]
					if call == nil {
						call = &chatCallDelta{}
						s.chatCalls[delta.Index] = call
					}
					call.ID += delta.ID
					call.Name += delta.Function.Name
					call.Arguments += delta.Function.Arguments
					if len(call.Arguments) > 16*1024 || len(call.ID) > 200 || len(call.Name) > 128 {
						return ErrLimit
					}
				}
			}
			if value := choice.Delta.Reasoning; value != "" {
				if err := s.countNativeThinking(value); err != nil {
					return err
				}
				if s.chatReasoning.Len() == 0 {
					if err := s.emit(Event{Type: "phase", Phase: "reasoning"}); err != nil {
						return err
					}
				}
				s.chatReasoning.WriteString(value)
				if s.deepseek != nil {
					if err := s.emitThinking(value); err != nil {
						return err
					}
				}
			}
			if choice.Delta.Content != "" || len(s.chatCalls) > 0 || choice.FinishReason != nil {
				if err := s.endThinking(); err != nil {
					return err
				}
			}
			if err := s.append("text", choice.Delta.Content); err != nil {
				return err
			}
			if choice.FinishReason != nil {
				s.finish = *choice.FinishReason
				if s.finish != "stop" && !(s.allowTools && s.finish == "tool_calls") {
					// Some endpoints include final counts in the same limited
					// response. Preserve them without waiting for another chunk.
					s.usage.contextFinal = (s.finish == "length" || s.finish == "content_filter") &&
						len(event.Usage) > 0 && string(event.Usage) != "null"
					return ErrIncomplete
				}
			}
		}
		// Streaming chat providers may attach provisional counts to deltas.
		// Only a usage chunk at or after the finish reason can be the final one.
		if s.finish == "" {
			s.usage.contextOutputKnown = false
		}
		// Providers may emit an error instead of choices.
		var failure struct {
			Error json.RawMessage `json:"error"`
		}
		json.Unmarshal(data, &failure)
		if len(failure.Error) > 0 {
			return ErrRemote
		}
	case "anthropic":
		switch event.Type {
		case "message_start":
			s.usage = anthropicUsage(event.Message.Usage)
			s.usage.contextOutputKnown = false
		case "content_block_start":
			if event.Index != s.blockCount || event.ContentBlock == nil {
				return ErrIncomplete
			}
			s.blocks[event.Index] = event.ContentBlock
			s.blockCount++
			var kind string
			json.Unmarshal(event.ContentBlock["type"], &kind)
			if kind == "tool_use" && !s.allowTools {
				return ErrIncomplete
			}
			var value string
			switch kind {
			case "thinking":
				if err := s.emit(Event{Type: "phase", Phase: "reasoning"}); err != nil {
					return err
				}
				json.Unmarshal(event.ContentBlock["thinking"], &value)
				return s.anthropicThinking(event.Index, value, false)
			case "text":
				json.Unmarshal(event.ContentBlock["text"], &value)
				return s.append("text", value)
			}
		case "content_block_delta":
			block := s.blocks[event.Index]
			if block == nil {
				return ErrIncomplete
			}
			var delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
			}
			if json.Unmarshal(event.Delta, &delta) != nil {
				return ErrIncomplete
			}
			var blockType string
			json.Unmarshal(block["type"], &blockType)
			field, value, expectedBlock := "", "", ""
			switch delta.Type {
			case "text_delta":
				field, value, expectedBlock = "text", delta.Text, "text"
			case "thinking_delta":
				field, value, expectedBlock = "thinking", delta.Thinking, "thinking"
			case "signature_delta":
				field, value, expectedBlock = "signature", delta.Signature, "thinking"
			case "input_json_delta":
				if !s.allowTools {
					return ErrIncomplete
				}
				field, value, expectedBlock = "_partial_input", delta.PartialJSON, "tool_use"
			default:
				return ErrIncomplete
			}
			if blockType != expectedBlock {
				return ErrIncomplete
			}
			var previous string
			json.Unmarshal(block[field], &previous)
			if len(previous)+len(value) > s.byteLimit() {
				return ErrLimit
			}
			block[field], _ = json.Marshal(previous + value)
			switch field {
			case "thinking":
				return s.anthropicThinking(event.Index, value, false)
			case "text":
				return s.append("text", value)
			}
		case "content_block_stop":
			if s.anthropicSummary {
				block := s.blocks[event.Index]
				var kind, value string
				json.Unmarshal(block["type"], &kind)
				if kind == "thinking" {
					json.Unmarshal(block["thinking"], &value)
					return s.anthropicThinking(event.Index, value, true)
				}
			}
		case "message_delta":
			var delta struct {
				StopReason string `json:"stop_reason"`
			}
			json.Unmarshal(event.Delta, &delta)
			s.finish = delta.StopReason
			usage := anthropicUsage(event.Usage)
			if usage.cacheInputKnown {
				s.usage = usage
			}
			if usage.Reported {
				s.usage.OutputTokens = usage.OutputTokens
				s.usage.Reported = true
			}
			s.usage.contextOutputKnown = usage.contextOutputKnown
		case "message_stop":
			s.usage.contextFinal = s.finish != ""
			if s.finish != "end_turn" && !(s.allowTools && s.finish == "tool_use") {
				return ErrIncomplete
			}
			blocks := make([]map[string]json.RawMessage, s.blockCount)
			for i := range blocks {
				block := s.blocks[i]
				if partial, ok := block["_partial_input"]; ok {
					var input string
					if json.Unmarshal(partial, &input) != nil || !json.Valid([]byte(input)) {
						return ErrIncomplete
					}
					block["input"] = json.RawMessage(input)
					delete(block, "_partial_input")
				}
				blocks[i] = block
			}
			s.native, _ = json.Marshal(blocks)
			s.complete = true
		case "error":
			return ErrRemote
		}
	}
	return nil
}

// Canonical completed blocks are authoritative. In particular Responses must
// preserve every reasoning item rather than reconstructing it from summaries.
func (s *streamCollector) finalize() error {
	// Keep original inputs only for dispatch. Project by block index to
	// preserve signed thinking, IDs and the order of mixed tool batches.
	var projected []json.RawMessage
	collect := func(index int, call aitools.Call) error {
		s.calls = append(s.calls, call)
		if !aitools.IsRegistrationTool(call.Name) {
			return nil
		}
		if projected == nil && json.Unmarshal(s.native, &projected) != nil {
			return ErrIncomplete
		}
		var fields map[string]json.RawMessage
		if index >= len(projected) || json.Unmarshal(projected[index], &fields) != nil {
			return ErrIncomplete
		}
		public := registrationArguments(call)
		if s.protocol == "responses" {
			fields["arguments"], _ = json.Marshal(string(public))
		} else {
			fields["input"] = public
		}
		projected[index], _ = json.Marshal(fields)
		return nil
	}
	if s.protocol == "responses" {
		var items []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Status    string `json:"status"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
			Summary []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"summary"`
		}
		if json.Unmarshal(s.native, &items) != nil {
			return ErrIncomplete
		}

		s.output.Reset()
		for outputIndex, item := range items {
			switch item.Type {
			case "message":
				for _, block := range item.Content {
					if block.Type == "output_text" {
						s.output.WriteString(block.Text)
					}
					if block.Type == "refusal" {
						s.output.WriteString(block.Refusal)
					}
				}
			case "reasoning":
				for index, block := range item.Content {
					if block.Type == "reasoning_text" {
						if err := s.thinkingPart(outputIndex, index, block.Text, true); err != nil {
							return err
						}
					}
				}
				for index, block := range item.Summary {
					if block.Type == "summary_text" {
						if err := s.summaryPart(outputIndex, index, block.Text, true); err != nil {
							return err
						}
					}
				}
			case "function_call":
				if item.Status != "" && item.Status != "completed" {
					return ErrIncomplete
				}
				if !s.allowTools {
					return ErrIncomplete
				}
				if err := collect(outputIndex, aitools.Call{ID: item.CallID, Name: item.Name, Arguments: json.RawMessage(item.Arguments)}); err != nil {
					return err
				}
			default:
				return ErrIncomplete
			}
		}
	}
	if s.protocol == "anthropic" {
		for index := 0; index < s.blockCount; index++ {
			block := s.blocks[index]
			var kind, signature string
			json.Unmarshal(block["type"], &kind)
			if kind != "text" && kind != "thinking" && kind != "redacted_thinking" && !(s.allowTools && kind == "tool_use") {
				return ErrIncomplete
			}
			if kind == "tool_use" {
				var id, name string
				json.Unmarshal(block["id"], &id)
				json.Unmarshal(block["name"], &name)
				if err := collect(index, aitools.Call{ID: id, Name: name, Arguments: block["input"]}); err != nil {
					return err
				}
			}
			if kind == "thinking" {
				json.Unmarshal(block["signature"], &signature)
				if signature == "" {
					return ErrIncomplete
				}
			}
		}
	}
	if s.output.Len()+s.reasoning.Len()+s.nativeThinkingBytes > s.byteLimit() {
		return ErrLimit
	}
	if err := validateCalls(s.calls); err != nil {
		return err
	}
	if projected != nil {
		s.native, _ = json.Marshal(projected)
	}
	if s.output.Len() == 0 && len(s.calls) == 0 {
		return ErrIncomplete
	}
	return nil
}

func cacheCounter(data json.RawMessage) bool {
	var value *int
	return len(data) > 0 && json.Unmarshal(data, &value) == nil && value != nil && *value >= 0
}

func openAIUsage(data json.RawMessage, responses bool) Usage {
	var raw struct {
		Input        int `json:"input_tokens"`
		Output       int `json:"output_tokens"`
		Prompt       int `json:"prompt_tokens"`
		Completion   int `json:"completion_tokens"`
		InputDetails struct {
			Cached int `json:"cached_tokens"`
			Write  int `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
		PromptDetails struct {
			Cached int `json:"cached_tokens"`
			Write  int `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if len(data) == 0 || string(data) == "null" || json.Unmarshal(data, &raw) != nil {
		return Usage{}
	}
	var object map[string]json.RawMessage
	json.Unmarshal(data, &object)
	if object["input_tokens"] == nil && object["prompt_tokens"] == nil && object["output_tokens"] == nil && object["completion_tokens"] == nil {
		return Usage{}
	}
	details := object["prompt_tokens_details"]
	inputReported := cacheCounter(object["prompt_tokens"])
	outputReported := cacheCounter(object["completion_tokens"])
	input, output, read, write := raw.Prompt, raw.Completion, raw.PromptDetails.Cached, raw.PromptDetails.Write
	if responses {
		details = object["input_tokens_details"]
		inputReported = cacheCounter(object["input_tokens"])
		outputReported = cacheCounter(object["output_tokens"])
		input, output, read, write = raw.Input, raw.Output, raw.InputDetails.Cached, raw.InputDetails.Write
	}
	var fields map[string]json.RawMessage
	json.Unmarshal(details, &fields)
	hasRead := cacheCounter(fields["cached_tokens"])
	hasWrite := cacheCounter(fields["cache_write_tokens"])
	if !hasRead {
		if value, ok := object["prompt_cache_hit_tokens"]; ok {
			if cacheCounter(value) && json.Unmarshal(value, &read) == nil {
				hasRead = true
			}
		}
	}
	var miss int
	missRaw, hasMiss := object["prompt_cache_miss_tokens"]
	if hasMiss {
		hasMiss = json.Unmarshal(missRaw, &miss) == nil
	}
	return Usage{InputTokens: input, OutputTokens: output, CacheReadTokens: read, CacheWriteTokens: write,
		Reported: true, InputIncludesCache: true, CacheReadReported: hasRead, CacheWriteReported: hasWrite, CacheMissTokens: miss,
		CacheMissReported: hasMiss, cacheInputKnown: inputReported && hasRead,
		contextInputKnown: inputReported, contextOutputKnown: outputReported}
}

func anthropicUsage(data json.RawMessage) Usage {
	var raw struct {
		Input  int `json:"input_tokens"`
		Output int `json:"output_tokens"`
		Read   int `json:"cache_read_input_tokens"`
		Write  int `json:"cache_creation_input_tokens"`
	}
	if len(data) == 0 || json.Unmarshal(data, &raw) != nil {
		return Usage{}
	}
	var fields map[string]json.RawMessage
	json.Unmarshal(data, &fields)
	if fields["input_tokens"] == nil && fields["output_tokens"] == nil {
		return Usage{}
	}
	hasRead := cacheCounter(fields["cache_read_input_tokens"])
	hasWrite := cacheCounter(fields["cache_creation_input_tokens"])
	inputKnown := cacheCounter(fields["input_tokens"]) && hasRead && hasWrite
	outputOnly := fields["input_tokens"] == nil && fields["cache_read_input_tokens"] == nil && fields["cache_creation_input_tokens"] == nil
	return Usage{InputTokens: raw.Input, OutputTokens: raw.Output, CacheReadTokens: raw.Read, CacheWriteTokens: raw.Write,
		Reported: true, InputIncludesCache: false, CacheReadReported: hasRead, CacheWriteReported: hasWrite,
		cacheInputKnown: inputKnown, contextInputKnown: inputKnown, contextOutputKnown: (inputKnown || outputOnly) && cacheCounter(fields["output_tokens"])}
}
