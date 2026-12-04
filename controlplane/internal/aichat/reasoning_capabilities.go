package aichat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

func decodeReasoningCapabilities(raw json.RawMessage) (*ReasoningCapabilities, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	if len(raw) > 4096 {
		return nil, fmt.Errorf("%w：推理能力声明过长", ErrInvalid)
	}
	var capabilities ReasoningCapabilities
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&capabilities); err != nil {
		return nil, fmt.Errorf("%w：推理能力声明格式错误", ErrInvalid)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("%w：推理能力声明格式错误", ErrInvalid)
	}
	if capabilities.NamedEfforts == nil {
		capabilities.NamedEfforts = []string{}
	}
	return &capabilities, nil
}

func validateReasoningCapabilities(protocol, effortFormat string, outputLimit int, capabilities *ReasoningCapabilities) error {
	if capabilities == nil {
		return nil
	}
	if protocol != "responses" && protocol != "chat-completions" && protocol != "anthropic" {
		return ErrInvalid
	}
	if len(capabilities.NamedEfforts) > 7 {
		return fmt.Errorf("%w：推理档位声明过多", ErrInvalid)
	}
	seen := make(map[string]bool)
	for _, effort := range capabilities.NamedEfforts {
		valid := false
		switch effort {
		case "low", "medium", "high", "max":
			valid = true
		case "minimal", "xhigh", "ultra":
			valid = protocol != "anthropic"
		}
		if !valid || seen[effort] {
			return fmt.Errorf("%w：推理档位不适用于该协议或存在重复", ErrInvalid)
		}
		seen[effort] = true
	}
	if numeric := capabilities.NumericRange; numeric != nil {
		if protocol == "anthropic" || effortFormat != "numeric" || numeric.Min < 1 || numeric.Max > 100 || numeric.Min > numeric.Max {
			return fmt.Errorf("%w：数值强度需启用数值格式，范围须在 1–100 内且下限不超过上限", ErrInvalid)
		}
	}
	if capabilities.SupportsAdaptive && protocol != "anthropic" {
		return fmt.Errorf("%w：当前协议不支持 Adaptive 模式", ErrInvalid)
	}
	if budget := capabilities.BudgetRange; budget != nil {
		if protocol != "anthropic" || budget.Min < 1024 || budget.Min > budget.Max || budget.Max >= outputLimit {
			return fmt.Errorf("%w：手动预算仅用于 Anthropic，范围须从至少 1024 tokens 起且低于最大输出", ErrInvalid)
		}
	}
	return nil
}

func validateDeclaredReasoning(model Model) error {
	capabilities := model.ReasoningCapabilities
	if err := validateReasoningCapabilities(model.Protocol, model.EffortFormat, model.MaxOutputTokens, capabilities); err != nil {
		return err
	}
	if model.ThinkingBudget != 0 {
		budget := capabilities.BudgetRange
		if model.Reasoning != "" || budget == nil || model.ThinkingBudget < budget.Min || model.ThinkingBudget > budget.Max {
			return fmt.Errorf("%w：手动预算超出该模型声明范围，或与其他推理模式同时指定", ErrInvalid)
		}
		return nil
	}
	switch model.Reasoning {
	case "":
		// Default omits the provider parameter; it never means disabled.
		return nil
	case "none":
		if capabilities.SupportsNone {
			return nil
		}
	case "adaptive":
		if capabilities.SupportsAdaptive {
			return nil
		}
	default:
		for _, effort := range capabilities.NamedEfforts {
			if model.Reasoning == effort {
				return nil
			}
		}
		if numeric := capabilities.NumericRange; numeric != nil {
			value, err := strconv.Atoi(model.Reasoning)
			if err == nil && value >= numeric.Min && value <= numeric.Max {
				return nil
			}
		}
	}
	return fmt.Errorf("%w：当前推理设置不在该模型声明的能力范围内，请重新选择", ErrInvalid)
}
