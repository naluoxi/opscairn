package sshgate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var testANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func stripANSI(s string) string {
	return testANSI.ReplaceAllString(s, "")
}

func TestResolveLocalePriority(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		user string
		want string
	}{
		{"LC_ALL overrides all", map[string]string{"LC_ALL": "ja_JP.UTF-8", "LC_MESSAGES": "zh_CN.UTF-8", "LANG": "fr_FR.UTF-8"}, "de-DE", "ja-JP"},
		{"LC_MESSAGES overrides LANG", map[string]string{"LC_ALL": "C", "LC_MESSAGES": "ko_KR.UTF-8", "LANG": "zh_CN.UTF-8"}, "en-US", "ko-KR"},
		{"LANG overrides user pref", map[string]string{"LANG": "zh_CN.UTF-8"}, "en-US", "zh-CN"},
		{"Traditional Chinese variants", map[string]string{"LANG": "zh_HK.UTF-8"}, "en-US", "zh-TW"},
		{"zh-Hant variant", map[string]string{"LANG": "zh_Hant_TW"}, "en-US", "zh-TW"},
		{"LC_CTYPE alone falls back to user", map[string]string{"LC_CTYPE": "UTF-8"}, "zh-CN", "zh-CN"},
		{"POSIX falls back to user", map[string]string{"LANG": "POSIX"}, "fr-FR", "fr-FR"},
		{"empty falls back to en-US", nil, "", "en-US"},
		{"invalid user pref falls back to en-US", nil, "xx-YY", "en-US"},
		{"unsupported POSIX falls back to user", map[string]string{"LANG": "ru_RU.UTF-8"}, "es-ES", "es-ES"},
		{"strip modifier", map[string]string{"LANG": "de_DE.UTF-8@euro"}, "", "de-DE"},
		{"pt_BR", map[string]string{"LANG": "pt_BR.UTF-8"}, "", "pt-BR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveLocale(tc.env, tc.user); got != tc.want {
				t.Fatalf("resolveLocale(%v, %q) = %q, want %q", tc.env, tc.user, got, tc.want)
			}
		})
	}
}

func TestAllNineLocalesComplete(t *testing.T) {
	wantLocales := []string{"en-US", "zh-CN", "zh-TW", "ja-JP", "ko-KR", "es-ES", "pt-BR", "fr-FR", "de-DE"}
	if len(termLocales) != len(wantLocales) {
		t.Fatalf("expected %d locales, got %d", len(wantLocales), len(termLocales))
	}
	for _, loc := range wantLocales {
		m, ok := termLocales[loc]
		if !ok {
			t.Fatalf("missing locale %q", loc)
		}
		fields := map[string]string{
			"AuthPublicKey":   m.AuthPublicKey,
			"AuthPassword":    m.AuthPassword,
			"AuthCertificate": m.AuthCertificate,
			"TargetCount":     m.TargetCount,
			"TOTPWarning":     m.TOTPWarning,
			"BoxTitle":        m.BoxTitle,
			"ColRoute":        m.ColRoute,
			"ColHost":         m.ColHost,
			"ColChannel":      m.ColChannel,
			"ColStatus":       m.ColStatus,
			"StatusOnline":    m.StatusOnline,
			"StatusOffline":   m.StatusOffline,
			"StatusSSH":       m.StatusSSH,
			"StatusUnavail":   m.StatusUnavail,
			"StatusUnknown":   m.StatusUnknown,
			"PageRange":       m.PageRange,
			"EmptyFiltered":   m.EmptyFiltered,
			"EmptyTargets":    m.EmptyTargets,
			"HintNormal":      m.HintNormal,
			"HintFilter":      m.HintFilter,
			"HintCommand":     m.HintCommand,
			"HintHelp":        m.HintHelp,
			"HelpTitle":       m.HelpTitle,
			"DirectPrompt":    m.DirectPrompt,
			"MsgOffline":      m.MsgOffline,
			"MsgUnavailable":  m.MsgUnavailable,
			"MsgInvalidRoute": m.MsgInvalidRoute,
			"MsgAmbiguous":    m.MsgAmbiguous,
			"MsgRefreshed":    m.MsgRefreshed,
			"MsgRefreshFail":  m.MsgRefreshFail,
			"MsgAccessChg":    m.MsgAccessChg,
			"MsgUnknownCmd":   m.MsgUnknownCmd,
			"MsgLangUsage":    m.MsgLangUsage,
			"MsgLangChanged":  m.MsgLangChanged,
			"ConnectedLine":   m.ConnectedLine,
			"ErrOpenTerminal": m.ErrOpenTerminal,
		}
		for name, val := range fields {
			if strings.TrimSpace(val) == "" {
				t.Errorf("locale %s missing field %s", loc, name)
			}
		}
	}
	en := messagesFor("en-US")
	if !strings.Contains(en.TOTPWarning, "WARNING: TOTP is disabled") || !strings.Contains(en.TOTPWarning, "public internet") {
		t.Fatalf("en-US TOTP warning missing required test contract phrases: %q", en.TOTPWarning)
	}
}

func TestDetectTermCaps(t *testing.T) {
	if c := detectTermCaps("dumb", map[string]string{"LANG": "zh_CN.UTF-8"}); c.color || c.utf8 {
		t.Fatalf("dumb should disable color and utf8: %+v", c)
	}
	if c := detectTermCaps("", nil); c.color || c.utf8 {
		t.Fatalf("empty TERM should disable color and utf8: %+v", c)
	}
	if c := detectTermCaps("xterm-256color", map[string]string{"LANG": "C"}); !c.color || c.utf8 {
		t.Fatalf("C locale should disable utf8 but keep color: %+v", c)
	}
	if c := detectTermCaps("xterm-256color", map[string]string{"LANG": "zh_CN.UTF-8"}); !c.color || !c.utf8 {
		t.Fatalf("UTF-8 xterm should enable both: %+v", c)
	}
	if c := detectTermCaps("xterm", nil); !c.color || !c.utf8 {
		t.Fatalf("unset locale xterm should default to both enabled: %+v", c)
	}
}

func TestBoxAlignmentCJKAndAllLocales(t *testing.T) {
	sample := []Target{
		{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "核心节点-上海", Availability: "online", Binding: "b1"},
		{HostID: 1, Host: 1, Number: 2, HostNumber: "001", ConnectionNumber: "02", HostName: "核心节点-上海", ConnectionID: 10, ConnectionName: "运维账号", RemoteUser: "deploy", Availability: "unknown", Binding: "b2"},
		{HostID: 2, Host: 2, Number: 1, HostNumber: "002", ConnectionNumber: "01", HostName: "prod-db-01\x1b[31m\u202e", Availability: "offline", Binding: "b3"},
		{HostID: 3, Host: 3, Number: 1, HostNumber: "003", ConnectionNumber: "01", HostName: "very-long-hostname-for-truncation-check-node-01", Availability: "unavailable"},
	}

	for _, win := range []size{{Cols: 80, Rows: 24}, {Cols: 120, Rows: 36}, {Cols: 44, Rows: 16}} {
		for loc, msg := range termLocales {
			for _, utf8OK := range []bool{true, false} {
				m := &menuState{
					username: "alice",
					method:   "publickey",
					hasTOTP:  false,
					choices:  sample,
					filter:   "核心",
					mode:     modeFilter,
					window:   win,
					caps:     termCaps{color: utf8OK, utf8: utf8OK},
					msg:      msg,
				}
				m.applyFilter(nil)
				plain := stripANSI(m.render())
				if strings.Contains(plain, "\u202e") || strings.Contains(plain, "\x1b") {
					t.Fatalf("unsanitized control/bidi in %s %+v", loc, win)
				}
				var boxWidths []int
				for _, line := range strings.Split(plain, "\r\n") {
					trimmed := strings.TrimLeft(line, " ")
					if trimmed == "" {
						continue
					}
					first := rune(trimmed[0])
					if utf8OK {
						if strings.HasPrefix(trimmed, "┌") || strings.HasPrefix(trimmed, "│") || strings.HasPrefix(trimmed, "├") || strings.HasPrefix(trimmed, "└") {
							boxWidths = append(boxWidths, displayWidth(trimmed))
						}
					} else {
						if first == '+' || first == '|' {
							boxWidths = append(boxWidths, displayWidth(trimmed))
						}
					}
				}
				if len(boxWidths) < 4 {
					t.Fatalf("missing box lines for %s %+v utf8=%v: %q", loc, win, utf8OK, plain)
				}
				for i := 1; i < len(boxWidths); i++ {
					if boxWidths[i] != boxWidths[0] {
						t.Fatalf("misaligned box in %s %+v utf8=%v: line 0 width=%d, line %d width=%d\n%s",
							loc, win, utf8OK, boxWidths[0], i, boxWidths[i], plain)
					}
				}
			}
		}
	}
}

func TestNarrowAndDumbFallback(t *testing.T) {
	choices := []Target{
		{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "web-01", Availability: "online", Binding: "b1"},
	}
	m := &menuState{
		username: "alice",
		method:   "publickey",
		hasTOTP:  true,
		choices:  choices,
		window:   size{Cols: 48, Rows: 24},
		caps:     termCaps{color: true, utf8: true},
		msg:      messagesFor("en-US"),
	}
	m.applyFilter(nil)
	out := stripANSI(m.render())
	if strings.Contains(out, `/ __ \____`) {
		t.Fatal("narrow terminal should collapse Slant logo")
	}
	if strings.Contains(out, "TOTP is disabled") {
		t.Fatal("TOTP warning should not show when TOTP is enabled")
	}

	m.window = size{Cols: 80, Rows: 24}
	m.caps = termCaps{color: false, utf8: false}
	raw := m.render()
	if strings.Contains(raw, "\x1b") {
		t.Fatal("dumb terminal should not emit ANSI escape sequences")
	}
	if !strings.Contains(raw, `+---`) || !strings.Contains(raw, `/ __ \____`) {
		t.Fatalf("expected ASCII box and Slant logo in dumb 80x24:\n%s", raw)
	}
}

func TestRunSelectorInteractionsAndZeroStolenBytes(t *testing.T) {
	makeChoices := func() []Target {
		return []Target{
			{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "alpha", Availability: "offline", Binding: "b1"},
			{HostID: 2, Host: 2, Number: 1, HostNumber: "002", ConnectionNumber: "01", HostName: "beta-security", Availability: "online", Binding: "b2"},
			{HostID: 3, Host: 3, Number: 1, HostNumber: "003", ConnectionNumber: "01", HostName: "gamma", Availability: "online", Binding: "b3"},
		}
	}

	t.Run("offline stays in menu then arrow down selects online", func(t *testing.T) {
		var bound Target
		var out bytes.Buffer
		// Enter on offline(001+01) -> stays in menu; Down arrow -> online(002+01); Enter -> connects; tail left intact.
		input := "\r\x1b[B\rREMAINING_CMD\n"
		reader := bufio.NewReader(strings.NewReader(input))
		changes := make(chan size)
		msg := messagesFor("zh-CN")
		err := runSelector(context.Background(), reader, &out, &size{Cols: 80, Rows: 24}, changes, termCaps{color: true, utf8: true}, &msg, selectorCallbacks{
			username:      "demo",
			method:        "publickey",
			hasTOTP:       false,
			choices:       func(context.Context) ([]Target, error) { return makeChoices(), nil },
			bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if bound.HostID != 2 {
			t.Fatalf("bound HostID = %d, want 2", bound.HostID)
		}
		if !strings.Contains(stripANSI(out.String()), "离线") {
			t.Fatal("expected offline warning message in output")
		}
		rest, _ := io.ReadAll(reader)
		if string(rest) != "REMAINING_CMD\n" {
			t.Fatalf("stolen or missing tail bytes: got %q", string(rest))
		}
		if !strings.HasPrefix(out.String(), ansiAltEnter) || !strings.HasSuffix(out.String(), ansiAltExit) {
			t.Fatal("expected alternate screen enter and clean exit")
		}
	})

	t.Run("filter then direct route keeps tail", func(t *testing.T) {
		var bound Target
		var out bytes.Buffer
		input := "/security\r003+01\rprintf ok\n"
		reader := bufio.NewReader(strings.NewReader(input))
		msg := messagesFor("en-US")
		err := runSelector(context.Background(), reader, &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: true, utf8: true}, &msg, selectorCallbacks{
			username:      "demo",
			method:        "publickey",
			hasTOTP:       true,
			choices:       func(context.Context) ([]Target, error) { return makeChoices(), nil },
			bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if bound.HostID != 3 {
			t.Fatalf("bound HostID = %d, want 3", bound.HostID)
		}
		rest, _ := io.ReadAll(reader)
		if string(rest) != "printf ok\n" {
			t.Fatalf("remaining bytes = %q, want %q", string(rest), "printf ok\n")
		}
	})

	t.Run("refresh updates offline to online", func(t *testing.T) {
		calls := 0
		var bound Target
		var out bytes.Buffer
		input := "r\r"
		reader := bufio.NewReader(strings.NewReader(input))
		msg := messagesFor("en-US")
		err := runSelector(context.Background(), reader, &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: false, utf8: true}, &msg, selectorCallbacks{
			username: "demo",
			method:   "publickey",
			hasTOTP:  true,
			choices: func(context.Context) ([]Target, error) {
				calls++
				list := makeChoices()
				if calls >= 2 {
					list[0].Availability = "online"
				}
				return list, nil
			},
			bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls < 2 || bound.HostID != 1 {
			t.Fatalf("expected refresh to make host 1 connectable: calls=%d bound=%d", calls, bound.HostID)
		}
	})

	t.Run("bind failure refreshes and stays unless identity invalid", func(t *testing.T) {
		attempts := 0
		var out bytes.Buffer
		input := "\r\x1b[B\r"
		reader := bufio.NewReader(strings.NewReader(input))
		msg := messagesFor("en-US")
		err := runSelector(context.Background(), reader, &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: false, utf8: true}, &msg, selectorCallbacks{
			username: "demo",
			method:   "publickey",
			hasTOTP:  true,
			choices: func(context.Context) ([]Target, error) {
				list := makeChoices()
				list[0].Availability = "online"
				return list, nil
			},
			bind: func(_ context.Context, tg Target) error {
				attempts++
				if attempts == 1 {
					return errors.New("stale")
				}
				return nil
			},
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if attempts != 2 || !strings.Contains(out.String(), "Access changed") {
			t.Fatalf("expected refresh+stay on bind failure: attempts=%d", attempts)
		}
	})

	t.Run("q quits cleanly", func(t *testing.T) {
		var out bytes.Buffer
		reader := bufio.NewReader(strings.NewReader("q"))
		msg := messagesFor("en-US")
		err := runSelector(context.Background(), reader, &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: true, utf8: true}, &msg, selectorCallbacks{
			username:      "demo",
			method:        "publickey",
			hasTOTP:       true,
			choices:       func(context.Context) ([]Target, error) { return makeChoices(), nil },
			bind:          func(context.Context, Target) error { return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
		if !errors.Is(err, errUserQuit) {
			t.Fatalf("expected errUserQuit on q, got %v", err)
		}
	})
}

func TestVimMotionsAndCommandMode(t *testing.T) {
	makeChoices := func() []Target {
		list := make([]Target, 30)
		for i := range list {
			avail := "online"
			connID := idgen.ID(0)
			if i%5 == 2 {
				avail = "offline"
			}
			if i%3 == 1 {
				avail = "unknown"
				connID = idgen.ID(100 + i)
			}
			list[i] = Target{
				HostID:           idgen.ID(i + 1),
				Host:             int64(i + 1),
				Number:           1,
				HostNumber:       fmt.Sprintf("%03d", i+1),
				ConnectionNumber: "01",
				HostName:         fmt.Sprintf("srv-%02d", i+1),
				ConnectionID:     connID,
				Availability:     avail,
				Binding:          "b",
			}
		}
		list[0].HostName = "dev-mac"
		list[0].Availability = "online"
		list[0].ConnectionID = 0
		return list
	}

	baseCB := func(bound *Target) selectorCallbacks {
		return selectorCallbacks{
			username:      "demo",
			method:        "publickey",
			hasTOTP:       false,
			choices:       func(context.Context) ([]Target, error) { return makeChoices(), nil },
			bind:          func(_ context.Context, tg Target) error { *bound = tg; return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		}
	}

	t.Run("G gg Ctrl+D Ctrl+U H M L motions", func(t *testing.T) {
		var bound Target
		var out bytes.Buffer
		msg := messagesFor("en-US")
		// G -> srv-30 (online), gg -> dev-mac, Ctrl+D -> half-page down, Ctrl+U -> back to top, L -> screen bottom, Enter
		input := "Ggg\x04\x15L\r"
		reader := bufio.NewReader(strings.NewReader(input))
		err := runSelector(context.Background(), reader, &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: true, utf8: true}, &msg, baseCB(&bound))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if bound.HostID == 0 || bound.HostID == 1 {
			t.Fatalf("expected L to move off top row, got HostID=%d", bound.HostID)
		}
	})

	t.Run("command scopes, lang switch, help, unknown, and :q", func(t *testing.T) {
		var bound Target
		var out bytes.Buffer
		msg := messagesFor("en-US")
		input := ":offline\r:online\r:agent\r:ssh\r:noh\r:f srv-0\r:all\r:lang ja\r:help\r\x1b:bogus\r:q\r"
		reader := bufio.NewReader(strings.NewReader(input))
		err := runSelector(context.Background(), reader, &out, &size{Cols: 100, Rows: 30}, make(chan size), termCaps{color: true, utf8: true}, &msg, baseCB(&bound))
		if !errors.Is(err, errUserQuit) {
			t.Fatalf("expected errUserQuit from :q, got %v", err)
		}
		if msg.Locale != "ja-JP" {
			t.Fatalf("expected :lang ja to update caller msg locale to ja-JP, got %s", msg.Locale)
		}
		plain := stripANSI(out.String())
		for _, want := range []string{"[offline]", "[online]", "[agent]", "[ssh]", "言語を切り替えました: ja-JP", "キー操作とコマンド", "不明なコマンド: :bogus"} {
			if !strings.Contains(plain, want) {
				t.Errorf("missing %q in command output", want)
			}
		}
	})

	t.Run(":c hostname and bare :001+01 connect directly", func(t *testing.T) {
		var bound Target
		var out bytes.Buffer
		msg := messagesFor("en-US")
		err := runSelector(context.Background(), bufio.NewReader(strings.NewReader(":c dev-mac\r")), &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: false, utf8: true}, &msg, baseCB(&bound))
		if err != nil || bound.HostName != "dev-mac" {
			t.Fatalf(":c dev-mac failed: err=%v bound=%+v", err, bound)
		}

		bound = Target{}
		out.Reset()
		err = runSelector(context.Background(), bufio.NewReader(strings.NewReader(":001+01\r")), &out, &size{Cols: 80, Rows: 24}, make(chan size), termCaps{color: false, utf8: true}, &msg, baseCB(&bound))
		if err != nil || bound.HostNumber != "001" || bound.ConnectionNumber != "01" {
			t.Fatalf(":001+01 failed: err=%v bound=%+v", err, bound)
		}
	})

	t.Run("Tab completion cycles commands and lang locales", func(t *testing.T) {
		got, ok := completeCommand("of", 0)
		if !ok || got != "offline" {
			t.Fatalf("expected offline, got %q ok=%v", got, ok)
		}
		got0, _ := completeCommand("o", 0)
		got1, _ := completeCommand("o", 1)
		if got0 != "offline" || got1 != "online" {
			t.Fatalf("expected cycle offline/online, got %q/%q", got0, got1)
		}
		gotLang, ok := completeCommand("lang zh", 0)
		if !ok || gotLang != "lang zh-CN" {
			t.Fatalf("expected lang zh-CN, got %q ok=%v", gotLang, ok)
		}
		gotLang2, _ := completeCommand("lang zh", 1)
		if gotLang2 != "lang zh-TW" {
			t.Fatalf("expected lang zh-TW, got %q", gotLang2)
		}
	})

	t.Run("help box alignment across all 9 locales and viewports", func(t *testing.T) {
		for _, win := range []size{{Cols: 80, Rows: 24}, {Cols: 120, Rows: 36}, {Cols: 48, Rows: 18}} {
			for loc, msg := range termLocales {
				m := &menuState{
					username: "demo",
					method:   "publickey",
					hasTOTP:  false,
					mode:     modeHelp,
					window:   win,
					caps:     termCaps{color: true, utf8: true},
					msg:      msg,
				}
				plain := stripANSI(m.render())
				var widths []int
				for _, line := range strings.Split(plain, "\r\n") {
					tr := strings.TrimLeft(line, " ")
					if strings.HasPrefix(tr, "┌") || strings.HasPrefix(tr, "│") || strings.HasPrefix(tr, "├") || strings.HasPrefix(tr, "└") {
						widths = append(widths, displayWidth(tr))
					}
				}
				if len(widths) < 5 {
					t.Fatalf("missing help box lines for %s %+v", loc, win)
				}
				for i := 1; i < len(widths); i++ {
					if widths[i] != widths[0] {
						t.Fatalf("help box misaligned for %s %+v: line0=%d line%d=%d\n%s", loc, win, widths[0], i, widths[i], plain)
					}
				}
			}
		}
	})
}

func TestReadKeyEventEnterAndEscDoNotBlockOnPipe(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	br := bufio.NewReader(pr)
	want, got, stop := startByteReader(br)
	defer close(stop)
	var parser keyParser

	// Single '\r' returns keyEnter immediately without waiting for another byte.
	want <- struct{}{}
	if _, err := pw.Write([]byte{'\r'}); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-got:
		if res.err != nil {
			t.Fatal(res.err)
		}
		events, needMore := parser.feed(res.b, res.buffered)
		if needMore || len(events) != 1 || events[0].kind != keyEnter {
			t.Fatalf("unexpected enter result: events=%+v needMore=%v", events, needMore)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("byte reader blocked on '\\r'")
	}

	// Standalone ESC transitions to parseEsc and flushes to keyEsc on timeout.
	want <- struct{}{}
	if _, err := pw.Write([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-got:
		if res.err != nil {
			t.Fatal(res.err)
		}
		events, needMore := parser.feed(res.b, res.buffered)
		if !needMore || len(events) != 0 {
			t.Fatalf("expected parseEsc wait, got events=%+v needMore=%v", events, needMore)
		}
		ev, ok := parser.flushTimeout()
		if !ok || ev.kind != keyEsc {
			t.Fatalf("expected flushed keyEsc, got ev=%+v ok=%v", ev, ok)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("byte reader blocked on ESC")
	}
}

func TestRefreshPreservesSelectionWhenEarlierRouteRemoved(t *testing.T) {
	makeList := func(ids ...int64) []Target {
		out := make([]Target, len(ids))
		for i, id := range ids {
			out[i] = Target{
				HostID:           idgen.ID(id),
				Host:             id,
				Number:           1,
				HostNumber:       fmt.Sprintf("%03d", id),
				ConnectionNumber: "01",
				HostName:         fmt.Sprintf("host-%d", id),
				Availability:     "online",
				Binding:          fmt.Sprintf("b%d", id),
			}
		}
		return out
	}
	calls := 0
	var bound Target
	var out bytes.Buffer
	msg := messagesFor("en-US")
	win := size{Cols: 80, Rows: 24}
	// Select host 3 (jj), refresh removing host 1 -> [2, 3, 4], press Enter -> must still bind host 3!
	err := runSelector(context.Background(), bufio.NewReader(strings.NewReader("jjr\r")), &out, &win, make(chan size), termCaps{color: false, utf8: true}, &msg, selectorCallbacks{
		username: "demo",
		method:   "publickey",
		hasTOTP:  true,
		choices: func(context.Context) ([]Target, error) {
			calls++
			if calls == 1 {
				return makeList(1, 2, 3, 4), nil
			}
			return makeList(2, 3, 4), nil
		},
		bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
		checkIdentity: func(context.Context) error { return nil },
		touch:         func() {},
		deny:          func() {},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bound.HostID != 3 {
		t.Fatalf("bound HostID = %d, want 3 (selection shifted after refresh!)", bound.HostID)
	}
}

func TestSelectorPropagatesLatestWindowSize(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	changes := make(chan size, 1)
	win := size{Cols: 80, Rows: 24}
	var out bytes.Buffer
	var bound Target
	msg := messagesFor("en-US")
	done := make(chan error, 1)
	go func() {
		done <- runSelector(context.Background(), bufio.NewReader(pr), &out, &win, changes, termCaps{color: false, utf8: true}, &msg, selectorCallbacks{
			username: "demo",
			method:   "publickey",
			hasTOTP:  true,
			choices: func(context.Context) ([]Target, error) {
				return []Target{{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "h1", Availability: "online", Binding: "b1"}}, nil
			},
			bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
	}()
	changes <- size{Cols: 132, Rows: 42}
	time.Sleep(30 * time.Millisecond)
	if _, err := pw.Write([]byte{'\r'}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if bound.HostID != 1 || win.Cols != 132 || win.Rows != 42 {
		t.Fatalf("window size not propagated: win=%+v bound=%d", win, bound.HostID)
	}
}

func TestSplitEscapeSequencesAcrossReads(t *testing.T) {
	t.Run("split down arrow across reads moves cursor and keeps tail", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		reader := bufio.NewReader(pr)
		var out bytes.Buffer
		var bound Target
		msg := messagesFor("en-US")
		win := size{Cols: 80, Rows: 24}
		done := make(chan error, 1)
		go func() {
			done <- runSelector(context.Background(), reader, &out, &win, make(chan size), termCaps{color: true, utf8: true}, &msg, selectorCallbacks{
				username: "demo",
				method:   "publickey",
				hasTOTP:  true,
				choices: func(context.Context) ([]Target, error) {
					return []Target{
						{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "h1", Availability: "online", Binding: "b1"},
						{HostID: 2, Host: 2, Number: 1, HostNumber: "002", ConnectionNumber: "01", HostName: "h2", Availability: "online", Binding: "b2"},
					}, nil
				},
				bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
				checkIdentity: func(context.Context) error { return nil },
				touch:         func() {},
				deny:          func() {},
			})
		}()
		time.Sleep(20 * time.Millisecond)
		for _, chunk := range [][]byte{{0x1b}, {'['}, {'B'}} {
			if _, err := pw.Write(chunk); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := pw.Write([]byte("\rTAIL\n")); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if bound.HostID != 2 {
			t.Fatalf("bound HostID = %d, want 2 (split ESC [ B was broken)", bound.HostID)
		}
		pw.Close()
		tail, _ := io.ReadAll(reader)
		if string(tail) != "TAIL\n" {
			t.Fatalf("remaining bytes = %q, want %q", string(tail), "TAIL\n")
		}
	})

	t.Run("standalone ESC times out and clears filter then q quits", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()
		var out bytes.Buffer
		msg := messagesFor("en-US")
		win := size{Cols: 80, Rows: 24}
		done := make(chan error, 1)
		go func() {
			done <- runSelector(context.Background(), bufio.NewReader(pr), &out, &win, make(chan size), termCaps{color: true, utf8: true}, &msg, selectorCallbacks{
				username: "demo",
				method:   "publickey",
				hasTOTP:  true,
				choices: func(context.Context) ([]Target, error) {
					return []Target{
						{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "alpha", Availability: "online", Binding: "b1"},
						{HostID: 2, Host: 2, Number: 1, HostNumber: "002", ConnectionNumber: "01", HostName: "beta", Availability: "online", Binding: "b2"},
					}, nil
				},
				bind:          func(context.Context, Target) error { return nil },
				checkIdentity: func(context.Context) error { return nil },
				touch:         func() {},
				deny:          func() {},
			})
		}()
		_, _ = pw.Write([]byte("/alpha\r"))
		time.Sleep(20 * time.Millisecond)
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(90 * time.Millisecond)
		_, _ = pw.Write([]byte("q"))
		if err := <-done; !errors.Is(err, errUserQuit) {
			t.Fatalf("expected errUserQuit, got %v", err)
		}
		if !strings.Contains(stripANSI(out.String()), "/alpha") {
			t.Fatal("expected filter to have been applied before ESC")
		}
	})
}

func TestTallViewportFillsMoreThan18Rows(t *testing.T) {
	choices := make([]Target, 35)
	for i := range choices {
		choices[i] = Target{
			HostID:           idgen.ID(i + 1),
			Host:             int64(i + 1),
			Number:           1,
			HostNumber:       fmt.Sprintf("%03d", i+1),
			ConnectionNumber: "01",
			HostName:         fmt.Sprintf("node-%02d", i+1),
			Availability:     "online",
			Binding:          "b",
		}
	}
	m := &menuState{
		username: "demo",
		method:   "publickey",
		hasTOTP:  false,
		choices:  choices,
		window:   size{Cols: 120, Rows: 38},
		caps:     termCaps{color: true, utf8: true},
		msg:      messagesFor("zh-CN"),
	}
	m.applyFilter(nil)
	plain := stripANSI(m.render())
	lines := strings.Split(strings.TrimSuffix(plain, "\r\n"), "\r\n")
	if len(lines) > 38 {
		t.Fatalf("rendered %d lines, exceeds terminal height 38:\n%s", len(lines), plain)
	}
	rowCount := 0
	for _, line := range lines {
		if strings.Contains(line, "node-") {
			rowCount++
		}
	}
	if rowCount <= 18 {
		t.Fatalf("expected >18 visible rows on 120x38 terminal, got %d", rowCount)
	}
}

func TestCommandLineOnLastLineWithVimColors(t *testing.T) {
	choices := []Target{
		{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "dev-mac", Availability: "online", Binding: "b"},
	}
	m := &menuState{
		username: "demo",
		method:   "publickey",
		hasTOTP:  false,
		choices:  choices,
		mode:     modeCommand,
		cmdBuf:   "offline",
		window:   size{Cols: 80, Rows: 24},
		caps:     termCaps{color: true, utf8: true},
		msg:      messagesFor("zh-CN"),
	}
	m.applyFilter(nil)
	raw := m.render()
	if !strings.HasSuffix(raw, ":offline"+ansiCursorShow) {
		t.Fatalf("expected command line with real cursor on very last line, got tail: %q", raw[len(raw)-60:])
	}
	if strings.Contains(raw, ansiBoldCyan+":offline") {
		t.Fatalf("command line should use standard Vim default color, not bold cyan")
	}
	plain := stripANSI(raw)
	hintIdx := strings.Index(plain, m.msg.HintCommand)
	cmdIdx := strings.LastIndex(plain, ":offline")
	if hintIdx < 0 || cmdIdx <= hintIdx {
		t.Fatalf("expected hint above command line: hintIdx=%d cmdIdx=%d\n%s", hintIdx, cmdIdx, plain)
	}

	m.mode = modeNormal
	m.statusMsg = "未知命令: :bogus"
	m.statusErr = true
	errRaw := m.render()
	if !strings.Contains(errRaw, ansiBoldRed+"未知命令: :bogus"+ansiReset) {
		t.Fatalf("expected Vim bold red error on status line, got tail: %q", errRaw[len(errRaw)-80:])
	}
}

func TestNarrowAndShortTerminalRespectsActualDimensions(t *testing.T) {
	choices := make([]Target, 30)
	for i := range choices {
		choices[i] = Target{
			HostID:           idgen.ID(i + 1),
			Host:             int64(i + 1),
			Number:           1,
			HostNumber:       fmt.Sprintf("%03d", i+1),
			ConnectionNumber: "01",
			HostName:         fmt.Sprintf("long-hostname-%02d", i+1),
			Availability:     "online",
			Binding:          "b",
		}
	}
	for _, win := range []size{{Cols: 32, Rows: 8}, {Cols: 24, Rows: 6}} {
		m := &menuState{
			username: "demo",
			method:   "publickey",
			hasTOTP:  false,
			choices:  choices,
			cursor:   14,
			window:   win,
			caps:     termCaps{color: true, utf8: true},
			msg:      messagesFor("zh-CN"),
		}
		m.applyFilter(nil)
		plain := stripANSI(m.render())
		lines := strings.Split(strings.TrimSuffix(plain, "\r\n"), "\r\n")
		if len(lines) > int(win.Rows) {
			t.Fatalf("viewport %+v overflowed rows: got %d\n%s", win, len(lines), plain)
		}
		for i, line := range lines {
			if w := displayWidth(line); w > int(win.Cols) {
				t.Fatalf("viewport %+v line %d overflowed cols: width=%d > %d (%q)", win, i, w, win.Cols, line)
			}
		}
		if !strings.Contains(plain, "015+01") {
			t.Fatalf("viewport %+v hid selected route 015+01:\n%s", win, plain)
		}
	}
}

func TestSplitCRLFEmitSingleEnter(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	var out bytes.Buffer
	var bound Target
	msg := messagesFor("en-US")
	win := size{Cols: 80, Rows: 24}
	done := make(chan error, 1)
	go func() {
		done <- runSelector(context.Background(), bufio.NewReader(pr), &out, &win, make(chan size), termCaps{color: false, utf8: true}, &msg, selectorCallbacks{
			username: "demo",
			method:   "publickey",
			hasTOTP:  true,
			choices: func(context.Context) ([]Target, error) {
				return []Target{{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "dev-mac", Availability: "online", Binding: "b1"}}, nil
			},
			bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
			checkIdentity: func(context.Context) error { return nil },
			touch:         func() {},
			deny:          func() {},
		})
	}()
	if _, err := pw.Write([]byte(":online\r")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := pw.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := pw.Write([]byte(":q\r")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errUserQuit) {
		t.Fatalf("expected errUserQuit (split LF must not trigger accidental connect), got err=%v bound=%+v", err, bound)
	}
	if bound.HostID != 0 {
		t.Fatalf("split LF unexpectedly connected to host %d", bound.HostID)
	}
}

func TestAmbiguousNumericRouteDoesNotFallbackToHostname(t *testing.T) {
	choices := []Target{
		{HostID: 1, Host: 1, Number: 1, HostNumber: "001", ConnectionNumber: "01", HostName: "alpha", Availability: "online", Binding: "b1"},
		{HostID: 1, Host: 1, Number: 2, HostNumber: "001", ConnectionNumber: "02", HostName: "alpha", ConnectionID: 20, ConnectionName: "ops", RemoteUser: "ops", Availability: "unknown", Binding: "b2"},
		{HostID: 2, Host: 2, Number: 1, HostNumber: "002", ConnectionNumber: "01", HostName: "backup-001", Availability: "online", Binding: "b3"},
	}
	if got, ambiguous := findTargetByArg("demo", "001", choices); got != nil || !ambiguous {
		t.Fatalf("findTargetByArg(001) = (%+v, %v), want (nil, true)", got, ambiguous)
	}
	var bound Target
	var out bytes.Buffer
	msg := messagesFor("en-US")
	win := size{Cols: 80, Rows: 24}
	err := runSelector(context.Background(), bufio.NewReader(strings.NewReader(":c 001\r:q\r")), &out, &win, make(chan size), termCaps{color: false, utf8: true}, &msg, selectorCallbacks{
		username:      "demo",
		method:        "publickey",
		hasTOTP:       true,
		choices:       func(context.Context) ([]Target, error) { return choices, nil },
		bind:          func(_ context.Context, tg Target) error { bound = tg; return nil },
		checkIdentity: func(context.Context) error { return nil },
		touch:         func() {},
		deny:          func() {},
	})
	if !errors.Is(err, errUserQuit) {
		t.Fatalf("expected errUserQuit, got %v (bound=%+v)", err, bound)
	}
	if bound.HostID != 0 {
		t.Fatalf("ambiguous :c 001 connected to host %d", bound.HostID)
	}
	if !strings.Contains(out.String(), msg.MsgAmbiguous) {
		t.Fatalf("expected ambiguous route message, got:\n%s", out.String())
	}
}
