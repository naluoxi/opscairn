package aichat

// DeepSeek's official API publishes reasoning_text (Responses) and
// reasoning_content (Chat Completions) as original thinking, without a summary.
// Only the current part can be read live. Completed text remains native history.
type deepseekThinking struct {
	parts  responseTextParts
	output int
	index  int
	live   bool
}

func (s *streamCollector) endThinking() error {
	t := s.deepseek
	if t == nil {
		return nil
	}
	if !t.live {
		return nil
	}
	t.live = false
	return s.emit(Event{Type: "thinking_done"})
}

func (s *streamCollector) emitThinking(value string) error {
	if value == "" {
		return nil
	}
	s.deepseek.live = true
	return s.emit(Event{Type: "thinking", Text: value})
}

func (s *streamCollector) thinkingPart(output, index int, value string, done bool) error {
	t := s.deepseek
	if t == nil {
		return nil
	}
	return t.parts.accept(output, index, value, done, func(suffix string, _ bool) error {
		if err := s.countNativeThinking(suffix); err != nil {
			return err
		}
		// A final suffix belongs only to the part that already streamed text.
		if done && (!t.live || t.output != output || t.index != index) {
			return nil
		}
		if t.live && (t.output != output || t.index != index) {
			if err := s.endThinking(); err != nil {
				return err
			}
		}
		t.output, t.index = output, index
		if err := s.emitThinking(suffix); err != nil {
			return err
		}
		if done {
			return s.endThinking()
		}
		return nil
	})
}
