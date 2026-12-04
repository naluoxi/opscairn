package operation

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const maxReviewInputBytes = 32 * 1024

// A notification describes an operation, not a user instruction. Trace its
// actual tool to the user turn, using that tool's own steering boundary.
type reviewAnchor struct {
	turn    idgen.ID
	through idgen.ID
}

func (s *ExecutionService) reviewAnchor(ctx context.Context, actor, conversation, tool idgen.ID, input *ReviewInput) (reviewAnchor, error) {
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE origin AS (
 SELECT t.id,t.source,t.trigger_execution_id,t.input,c.steering_through_id
 FROM ai_tool_calls c JOIN ai_turns t ON t.id=c.turn_id
 WHERE c.id=$1 AND t.user_id=$2 AND t.conversation_id=$3
 UNION ALL
 SELECT t.id,t.source,t.trigger_execution_id,t.input,c.steering_through_id FROM origin p
 JOIN execution_operations o ON o.id=p.trigger_execution_id AND o.user_id=$2 AND o.conversation_id=$3
 JOIN ai_tool_calls c ON c.id=o.tool_id JOIN ai_turns t ON t.id=c.turn_id
 WHERE p.source='execution' AND t.id<p.id AND t.user_id=$2 AND t.conversation_id=$3)
SELECT p.id,p.source,COALESCE(p.trigger_execution_id,0),p.steering_through_id,COALESCE(m.id,0),
COALESCE(m.content,CASE WHEN p.source='user' THEN p.input ELSE '' END)
FROM origin p LEFT JOIN LATERAL (
 SELECT id,content FROM ai_user_messages WHERE user_id=$2 AND conversation_id=$3
 AND applied_turn_id=p.id AND mode='steer' AND status='included' AND id<=p.steering_through_id
 ORDER BY id DESC LIMIT 1) m ON true ORDER BY p.id DESC`, tool, actor, conversation)
	if err != nil {
		return reviewAnchor{}, err
	}
	defer rows.Close()
	var anchor reviewAnchor
	var source string
	for rows.Next() {
		var turn, trigger, through, message idgen.ID
		var text string
		if err := rows.Scan(&turn, &source, &trigger, &through, &message, &text); err != nil {
			return anchor, err
		}
		if anchor.turn == 0 {
			anchor = reviewAnchor{turn: turn, through: through}
			input.TriggerExecutionID = trigger
		}
		if input.UserRequestTurnID == 0 && (message != 0 || source == "user") {
			input.UserRequest, input.UserRequestTurnID, input.UserRequestMessageID = text, turn, message
		}
	}
	if err := rows.Err(); err != nil {
		return anchor, err
	}
	if anchor.turn == 0 {
		return anchor, ErrExecution
	}
	if source != "user" {
		input.addHistoryGap("origin_unavailable")
	}
	return anchor, nil
}

func (input *ReviewInput) addHistoryGap(reason string) {
	if !slices.Contains(input.HistoryGaps, reason) {
		input.HistoryGaps = append(input.HistoryGaps, reason)
	}
}

func (s *ExecutionService) reviewConversationContext(ctx context.Context, actor *auth.User, conversation idgen.ID, anchor reviewAnchor, input *ReviewInput) error {
	// Reserve the exact request, transaction/trigger facts and all possible gap
	// labels before spending bytes on optional history. Count encoded JSON.
	base := *input
	base.HistoryGaps = []string{"budget", "selection_unresolved", "origin_unavailable", "withheld"}
	encoded, err := json.Marshal(base)
	if err != nil {
		return err
	}
	room := maxReviewInputBytes - len(encoded) - len(`,"conversation_context":[]`)
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id,message_id,content FROM (
 SELECT id AS turn_id,0::bigint AS message_id,input AS content FROM ai_turns
 WHERE user_id=$1 AND conversation_id=$2 AND id<=$3 AND source='user'
 UNION ALL
 SELECT m.applied_turn_id,m.id,m.content FROM ai_user_messages m
 JOIN ai_turns t ON t.id=m.applied_turn_id AND t.user_id=m.user_id AND t.conversation_id=m.conversation_id
 WHERE m.user_id=$1 AND m.conversation_id=$2 AND m.mode='steer' AND m.status='included'
 AND (t.id<$3 OR (t.id=$3 AND m.id<=$4))) inputs
ORDER BY turn_id DESC,message_id DESC`, actor.ID, conversation, anchor.turn, anchor.through)
	if err != nil {
		return err
	}
	withheldBytes := 0
	for rows.Next() {
		message := ReviewContextMessage{Role: "user", Source: "authenticated_user"}
		if err := rows.Scan(&message.TurnID, &message.MessageID, &message.Content); err != nil {
			rows.Close()
			return err
		}
		authorizing := message.TurnID == input.UserRequestTurnID && message.MessageID == input.UserRequestMessageID
		if len(message.Content) > maxReviewInputBytes {
			input.addHistoryGap("budget")
			break
		}
		if message.TurnID != anchor.turn && !authorizing {
			safe, withheld := reviewHistoryText(message.Content)
			if withheld {
				input.addHistoryGap("withheld")
				withheldBytes += len(message.Content) + 1
				if withheldBytes >= maxReviewInputBytes {
					input.addHistoryGap("budget")
					break
				}
				continue
			}
			if safe != message.Content {
				message.Source, message.Content = redactedHistorySource, safe
			}
		}
		encoded, err := json.Marshal(message)
		if err != nil {
			rows.Close()
			return err
		}
		if len(encoded)+1 > room {
			// Even when user_request separately carries this text, its
			// surrounding question/choices can no longer be verified.
			input.addHistoryGap("budget")
			break
		}
		room -= len(encoded) + 1
		input.ConversationContext = append(input.ConversationContext, message)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	slices.Reverse(input.ConversationContext)
	return s.reviewSelections(ctx, actor.ID, conversation, anchor.turn, input, room)
}

var reviewSelection = regexp.MustCompile(`(?i)^(?:(?:选(?:择)?|用|按|就|采用|执行|同意|pick|choose|use|go with)?\s*(?:方案|选项|option|第)?\s*([0-9]{1,2}|[A-Z]|[一二三四五六七八九十])\s*(?:个(?:方案|选项)?|项|种|号)?|继续|照上面(?:的)?(?:办|做)|按刚才(?:的)?(?:办|做)|continue|proceed|go ahead)[。.!！\s]*$`)

var reviewExplicitOrdinal = regexp.MustCompile(`(?i)(?:(?:^\s*|(?:选(?:择)?|用|要|按)\s*)第\s*([0-9]{1,2}|[一二三四五六七八九十])\s*(?:个|项|种|条)(?:$|[\s，。？！、,.!?])|(?:选项\s*|方案\s*|\boption\b\s+)([A-Z]|[0-9]{1,2})(?:\b|[。，、]))`)

type reviewChoiceSet struct {
	turn    idgen.ID
	source  string
	excerpt string
}

// Batch adjacent visible replies for the retained user turns. Only the
// current request and its source-linked predecessors can consume their choices.
func (s *ExecutionService) reviewChoiceSets(ctx context.Context, actor, conversation idgen.ID, turns []int64) (map[idgen.ID]reviewChoiceSet, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id,p.id,p.source,
 CASE WHEN octet_length(p.reply)<=$4 THEN p.reply ELSE '' END,
 octet_length(p.reply)>$4 AND p.reply ~ '(?n)^[[:blank:]]*([0-9]{1,2}[.)、]|[A-Z][.)、]|[-*] \*\*[A-Z0-9])'
 FROM unnest($3::bigint[]) u(id)
 CROSS JOIN LATERAL (
 SELECT id,source,CASE WHEN status='completed' THEN
  CASE WHEN jsonb_array_length(segments)=0 THEN output WHEN segments->-1->>'type'='text' THEN segments->-1->>'text' ELSE '' END ELSE '' END AS reply
 FROM ai_turns WHERE user_id=$1 AND conversation_id=$2 AND id<u.id
 AND (source='user' OR output<>'' OR jsonb_array_length(segments)>0) ORDER BY id DESC LIMIT 1) p`, actor, conversation, turns, maxReviewInputBytes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sets := map[idgen.ID]reviewChoiceSet{}
	for rows.Next() {
		var turn idgen.ID
		var set reviewChoiceSet
		var reply string
		var oversized bool
		if err := rows.Scan(&turn, &set.turn, &set.source, &reply, &oversized); err != nil {
			return nil, err
		}
		var present bool
		set.excerpt, present = reviewOptions(reply)
		if oversized || present {
			sets[turn] = set
		}
	}
	return sets, rows.Err()
}

// Ordinary messages have no reply-to or option ID. Recover the actual option
// set next to the user's words; the reviewer interprets the complete reply.
func (s *ExecutionService) reviewSelections(ctx context.Context, actor, conversation, turn idgen.ID, input *ReviewInput, room int) error {
	messages := input.ConversationContext
	questions := map[idgen.ID]bool{}
	var turns []int64
	for _, message := range messages {
		if message.MessageID == 0 {
			questions[message.TurnID] = true
			turns = append(turns, int64(message.TurnID))
		}
	}
	sets, err := s.reviewChoiceSets(ctx, actor, conversation, turns)
	if err != nil {
		return err
	}
	needed := map[idgen.ID]bool{turn: true, input.UserRequestTurnID: true}
	options := map[idgen.ID]ReviewContextMessage{}
	for i := len(messages) - 1; i >= 0; i-- {
		selection := messages[i]
		if !needed[selection.TurnID] {
			continue
		}
		match := reviewSelection.FindStringSubmatch(strings.TrimSpace(selection.Content))
		selected := ""
		if match != nil {
			selected = match[1]
		} else if ordinal := reviewExplicitOrdinal.FindStringSubmatch(selection.Content); ordinal != nil {
			selected = ordinal[1] + ordinal[2]
		}
		refers := match != nil || selected != ""
		if selection.MessageID != 0 {
			// There is no persisted binding to the assistant segment a steer answered.
			if refers {
				input.addHistoryGap("selection_unresolved")
			}
			continue
		}
		set, present := sets[selection.TurnID]
		if !present {
			if refers {
				input.addHistoryGap("selection_unresolved")
			}
			continue
		}
		if !questions[set.turn] || set.source != "user" || set.excerpt == "" {
			input.addHistoryGap("selection_unresolved")
			continue
		}
		if refers && (selected == "" || !reviewOptionMatches(set.excerpt, selected)) {
			input.addHistoryGap("selection_unresolved")
		}
		option := ReviewContextMessage{TurnID: set.turn, Role: "assistant", Source: "original_option_excerpt", Content: set.excerpt}
		data, err := json.Marshal(option)
		if err != nil {
			return err
		}
		if len(data)+1 > room {
			input.addHistoryGap("budget")
			continue
		}
		room -= len(data) + 1
		options[set.turn] = option
		needed[set.turn] = true
	}
	if len(options) != 0 {
		input.ConversationContext = make([]ReviewContextMessage, 0, len(messages)+len(options))
		for i, message := range messages {
			input.ConversationContext = append(input.ConversationContext, message)
			if i+1 < len(messages) && messages[i+1].TurnID == message.TurnID {
				continue
			}
			if option, exists := options[message.TurnID]; exists {
				input.ConversationContext = append(input.ConversationContext, option)
			}
		}
	}
	return nil
}

func reviewOptionMatches(excerpt, selected string) bool {
	if excerpt == "" {
		return false
	}
	for i, digit := range []rune("一二三四五六七八九十") {
		if string(digit) == selected {
			selected = strconv.Itoa(i + 1)
			break
		}
	}
	for _, line := range strings.Split(excerpt, "\n") {
		label := reviewOptionLine.FindStringSubmatch(line)
		if label != nil && strings.EqualFold(label[1]+label[2], selected) {
			return true
		}
	}
	return false
}
