package sshgate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"
)

var errUserQuit = errors.New("user quit")

const (
	ansiReset     = "\x1b[0m"
	ansiBold      = "\x1b[1m"
	ansiDim       = "\x1b[2m"
	ansiCyan      = "\x1b[36m"
	ansiBoldCyan  = "\x1b[1;36m"
	ansiSelRow    = "\x1b[1;36;7m"
	ansiGreen     = "\x1b[32m"
	ansiBoldGreen = "\x1b[1;32m"
	ansiBlue      = "\x1b[34m"
	ansiYellow    = "\x1b[33m"
	ansiBoldYel   = "\x1b[1;33m"
	ansiRed       = "\x1b[31m"
	ansiBoldRed   = "\x1b[1;31m"

	ansiAltEnter   = "\x1b[?1049h\x1b[?25l"
	ansiAltExit    = "\x1b[?25h\x1b[?1049l"
	ansiCursorHide = "\x1b[?25l"
	ansiCursorShow = "\x1b[?25h"
	ansiClearHome  = "\x1b[H\x1b[2J"
)

// Option 3: verbatim connected FIGlet Slant wordmark.
var slantLogoLines = [6]string{
	`    ____             ______      _`,
	`   / __ \____  _____/ ____/___ _(_)________`,
	`  / / / / __ \/ ___/ /   / __ ` + "`" + `/ / ___/ __ \`,
	` / /_/ / /_/ (__  ) /___/ /_/ / / /  / / / /`,
	` \____/ .___/____/\____/\__,_/_/_/  /_/ /_/`,
	`     /_/`,
}

// Asset and connection names are untrusted terminal output. Strip control
// characters and bidi formatting before displaying them in the selector.
func label(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || isBidiControl(r) {
			return ' '
		}
		return r
	}, s)
}

func isBidiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func runeWidth(r rune) int {
	if r < 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	default:
		return 1
	}
}

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeWidth(r)
	}
	return w
}

func truncateWidth(s string, maxCols int, utf8OK bool) string {
	if maxCols <= 0 {
		return ""
	}
	if displayWidth(s) <= maxCols {
		return s
	}
	ellipsis := "..."
	ellipsisW := 3
	if utf8OK {
		ellipsis = "…"
		ellipsisW = 1
	}
	if maxCols <= ellipsisW {
		if maxCols == 1 && utf8OK {
			return "…"
		}
		var b strings.Builder
		w := 0
		for _, r := range s {
			rw := runeWidth(r)
			if w+rw > maxCols {
				break
			}
			b.WriteRune(r)
			w += rw
		}
		return b.String()
	}
	limit := maxCols - ellipsisW
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := runeWidth(r)
		if w+rw > limit {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteString(ellipsis)
	return b.String()
}

func padRightWidth(s string, cols int, utf8OK bool) string {
	s = truncateWidth(s, cols, utf8OK)
	pad := cols - displayWidth(s)
	if pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func wrapText(s string, maxCols int) []string {
	if maxCols <= 1 {
		return []string{s}
	}
	if displayWidth(s) <= maxCols {
		return []string{s}
	}
	words := strings.Fields(s)
	// For CJK-heavy strings without spaces between clauses, wrap by rune display width
	// instead of jumping an entire long clause onto the next line.
	longWord := len(words) <= 2
	for _, word := range words {
		if displayWidth(word) > maxCols/2 {
			longWord = true
			break
		}
	}
	if longWord {
		return wrapRunes(s, maxCols)
	}
	var lines []string
	var cur strings.Builder
	w := 0
	for _, word := range words {
		ww := displayWidth(word)
		if w == 0 {
			if ww <= maxCols {
				cur.WriteString(word)
				w = ww
			} else {
				for _, chunk := range wrapRunes(word, maxCols) {
					lines = append(lines, chunk)
				}
			}
			continue
		}
		if w+1+ww <= maxCols {
			cur.WriteByte(' ')
			cur.WriteString(word)
			w += 1 + ww
		} else {
			lines = append(lines, cur.String())
			cur.Reset()
			w = 0
			if ww <= maxCols {
				cur.WriteString(word)
				w = ww
			} else {
				for _, chunk := range wrapRunes(word, maxCols) {
					lines = append(lines, chunk)
				}
			}
		}
	}
	if cur.Len() > 0 {
		lines = append(lines, cur.String())
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func wrapRunes(s string, maxCols int) []string {
	var out []string
	var cur strings.Builder
	w := 0
	for _, r := range s {
		rw := runeWidth(r)
		if w > 0 && w+rw > maxCols {
			out = append(out, cur.String())
			cur.Reset()
			w = 0
		}
		cur.WriteRune(r)
		w += rw
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func style(caps termCaps, code, text string) string {
	if !caps.color || text == "" {
		return text
	}
	return code + text + ansiReset
}

func targetRoute(t Target) string {
	return t.HostNumber + "+" + t.ConnectionNumber
}

func targetChannel(t Target) string {
	if t.ConnectionID == 0 {
		return "Agent"
	}
	name := strings.TrimSpace(label(t.ConnectionName))
	user := strings.TrimSpace(label(t.RemoteUser))
	if user != "" {
		if name != "" {
			return fmt.Sprintf("SSH · %s (%s)", name, user)
		}
		return fmt.Sprintf("SSH (%s)", user)
	}
	if name != "" {
		return "SSH · " + name
	}
	return "SSH"
}

func targetChannelASCII(t Target) string {
	if t.ConnectionID == 0 {
		return "Agent"
	}
	name := strings.TrimSpace(label(t.ConnectionName))
	user := strings.TrimSpace(label(t.RemoteUser))
	if user != "" {
		if name != "" {
			return fmt.Sprintf("SSH - %s (%s)", name, user)
		}
		return fmt.Sprintf("SSH (%s)", user)
	}
	if name != "" {
		return "SSH - " + name
	}
	return "SSH"
}

func targetSearchText(t Target) string {
	return strings.ToLower(strings.Join([]string{
		targetRoute(t),
		label(t.HostName),
		targetChannel(t),
		t.Availability,
	}, " "))
}

func authMethodLabel(method string, msg termMessages) string {
	switch method {
	case "publickey":
		return msg.AuthPublicKey
	case "keyboard-interactive":
		return msg.AuthPassword
	case "certificate":
		return msg.AuthCertificate
	default:
		return label(method)
	}
}

func formatStatusBadge(t Target, caps termCaps, msg termMessages) (plain, colored string, isDim bool) {
	var dot, text, colorCode string
	switch t.Availability {
	case "online":
		if caps.utf8 {
			dot = "●"
		} else {
			dot = "*"
		}
		text = msg.StatusOnline
		colorCode = ansiBoldGreen
	case "offline":
		if caps.utf8 {
			dot = "○"
		} else {
			dot = "-"
		}
		text = msg.StatusOffline
		colorCode = ansiDim
		isDim = true
	case "unavailable":
		if caps.utf8 {
			dot = "×"
		} else {
			dot = "x"
		}
		text = msg.StatusUnavail
		colorCode = ansiDim
		isDim = true
	default:
		if t.ConnectionID != 0 {
			if caps.utf8 {
				dot = "◌"
			} else {
				dot = "o"
			}
			text = msg.StatusSSH
			colorCode = ansiCyan
		} else {
			dot = "?"
			text = msg.StatusUnknown
			colorCode = ansiDim
			isDim = true
		}
	}
	plain = dot + " " + text
	colored = style(caps, colorCode, plain)
	return plain, colored, isDim
}

func formatTOTPWarning(caps termCaps, msg termMessages, maxCols int) string {
	prefix := "[!] "
	bodyWidth := maxCols - 6
	if bodyWidth < 20 {
		bodyWidth = 20
	}
	lines := wrapText(msg.TOTPWarning, bodyWidth)
	var b strings.Builder
	for i, line := range lines {
		if i == 0 {
			b.WriteString("  ")
			b.WriteString(style(caps, ansiBoldYel, prefix))
			b.WriteString(style(caps, ansiYellow, line))
			b.WriteString("\r\n")
		} else {
			b.WriteString("      ")
			b.WriteString(style(caps, ansiYellow, line))
			b.WriteString("\r\n")
		}
	}
	return b.String()
}

func formatConnectedLine(t Target, caps termCaps, msg termMessages) string {
	ch := targetChannel(t)
	if !caps.utf8 {
		ch = targetChannelASCII(t)
	}
	line := fmt.Sprintf(msg.ConnectedLine, targetRoute(t), strings.TrimSpace(label(t.HostName)), ch)
	if !caps.color {
		return "  " + line + "\r\n"
	}
	return "  " + ansiDim + line + ansiReset + "\r\n"
}

type boxChars struct {
	tl, tr, bl, br, h, v, ml, mr string
}

func getBoxChars(utf8OK bool) boxChars {
	if utf8OK {
		return boxChars{
			tl: "┌", tr: "┐", bl: "└", br: "┘",
			h: "─", v: "│", ml: "├", mr: "┤",
		}
	}
	return boxChars{
		tl: "+", tr: "+", bl: "+", br: "+",
		h: "-", v: "|", ml: "+", mr: "+",
	}
}

type menuMode int

const (
	modeNormal menuMode = iota
	modeFilter
	modeCommand
	modeHelp
)

type menuState struct {
	username  string
	method    string
	hasTOTP   bool
	choices   []Target
	filtered  []Target
	cursor    int
	scroll    int
	scope     string
	filter    string
	directBuf string
	cmdBuf    string
	pendingG  bool
	tabBase   string
	tabIdx    int
	mode      menuMode
	statusMsg string
	statusErr bool
	window    size
	caps      termCaps
	msg       termMessages
}

func matchesScope(t Target, scope string) bool {
	switch scope {
	case "":
		return true
	case "online":
		return t.Availability == "online"
	case "offline":
		return t.Availability == "offline"
	case "agent":
		return t.ConnectionID == 0
	case "ssh":
		return t.ConnectionID != 0
	default:
		return true
	}
}

func (m *menuState) applyFilter(keepTarget *Target) {
	// Copy before clearing m.filtered because keepTarget may alias an element of it.
	var keep Target
	hasKeep := keepTarget != nil
	if hasKeep {
		keep = *keepTarget
	}
	q := strings.ToLower(m.filter)
	m.filtered = m.filtered[:0]
	for _, t := range m.choices {
		if matchesScope(t, m.scope) && (q == "" || strings.Contains(targetSearchText(t), q)) {
			m.filtered = append(m.filtered, t)
		}
	}
	if hasKeep {
		for i, t := range m.filtered {
			if t.HostID == keep.HostID && t.ConnectionID == keep.ConnectionID {
				m.cursor = i
				return
			}
		}
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

func (m *menuState) selectedTarget() *Target {
	if len(m.filtered) == 0 || m.cursor < 0 || m.cursor >= len(m.filtered) {
		return nil
	}
	return &m.filtered[m.cursor]
}

func (m *menuState) adjustScroll(visibleRows int) {
	if visibleRows < 1 {
		visibleRows = 1
	}
	if m.cursor < m.scroll {
		m.scroll = m.cursor
	}
	if m.cursor >= m.scroll+visibleRows {
		m.scroll = m.cursor - visibleRows + 1
	}
	maxScroll := len(m.filtered) - visibleRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	if m.scroll > maxScroll {
		m.scroll = maxScroll
	}
	if m.scroll < 0 {
		m.scroll = 0
	}
}

type columnLayout struct {
	innerWidth int
	routeW     int
	hostW      int
	chanW      int
	statusW    int
	gap        int
}

func computeColumns(innerWidth int, rows []Target, caps termCaps, msg termMessages) columnLayout {
	const markerW = 3 // " > " or "   "
	gap := 2
	if innerWidth < 50 {
		gap = 1
	}
	routeW := displayWidth(msg.ColRoute)
	if routeW < 6 {
		routeW = 6
	}
	statusW := displayWidth(msg.ColStatus)
	for _, t := range rows {
		if rw := displayWidth(targetRoute(t)); rw > routeW {
			routeW = rw
		}
		plain, _, _ := formatStatusBadge(t, caps, msg)
		if sw := displayWidth(plain); sw > statusW {
			statusW = sw
		}
	}
	if statusW < 6 {
		statusW = 6
	}
	// Minimum trailing padding inside right border.
	rightPad := 1
	avail := innerWidth - markerW - routeW - statusW - gap*3 - rightPad
	if avail < 4 {
		avail = 4
	}
	// Natural desired widths for host and channel.
	wantHost := displayWidth(msg.ColHost)
	wantChan := displayWidth(msg.ColChannel)
	for _, t := range rows {
		if hw := displayWidth(strings.TrimSpace(label(t.HostName))); hw > wantHost {
			wantHost = hw
		}
		ch := targetChannel(t)
		if !caps.utf8 {
			ch = targetChannelASCII(t)
		}
		if cw := displayWidth(ch); cw > wantChan {
			wantChan = cw
		}
	}
	if wantHost < 4 {
		wantHost = 4
	}
	if wantChan < 4 {
		wantChan = 4
	}
	hostW, chanW := wantHost, wantChan
	if hostW+chanW > avail {
		// Split proportionally, ensuring both stay readable.
		hostW = avail * 46 / 100
		if hostW < 2 {
			hostW = 2
		}
		chanW = avail - hostW
		if chanW < 2 && avail >= 4 {
			chanW = 2
			hostW = avail - chanW
		}
	} else {
		// Distribute spare width nicely without pushing status too far right.
		extra := avail - (hostW + chanW)
		if extra > 0 {
			addHost := extra / 2
			hostW += addHost
			chanW += extra - addHost
		}
	}
	return columnLayout{
		innerWidth: innerWidth,
		routeW:     routeW,
		hostW:      hostW,
		chanW:      chanW,
		statusW:    statusW,
		gap:        gap,
	}
}

func (m *menuState) render() string {
	cols := int(m.window.Cols)
	rows := int(m.window.Rows)
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	if cols < 36 || rows < 10 {
		return m.renderCompact(cols, rows)
	}
	bc := getBoxChars(m.caps.utf8)
	var b strings.Builder

	indent := "  "
	if cols < 50 {
		indent = ""
	}
	contentW := cols - len(indent)
	if contentW > 96 {
		contentW = 96
	}

	meta := fmt.Sprintf("SSH Gateway · %s · %s · %s",
		label(m.username),
		authMethodLabel(m.method, m.msg),
		fmt.Sprintf(m.msg.TargetCount, len(m.choices)),
	)
	if !m.caps.utf8 {
		meta = strings.ReplaceAll(meta, " · ", " - ")
	}

	headerLines := 0
	if cols >= 52 && rows >= 18 {
		for i := 0; i < 5; i++ {
			line := slantLogoLines[i]
			if len(line)+len(indent) > cols {
				line = line[:cols-len(indent)]
			}
			b.WriteString(indent)
			b.WriteString(style(m.caps, ansiBoldCyan, line))
			b.WriteString("\r\n")
		}
		metaRoom := cols - len(indent) - len(slantLogoLines[5]) - 3
		line6 := indent + style(m.caps, ansiBoldCyan, slantLogoLines[5])
		if metaRoom >= 12 {
			line6 += "   " + style(m.caps, ansiDim, truncateWidth(meta, metaRoom, m.caps.utf8))
		}
		b.WriteString(line6)
		b.WriteString("\r\n\r\n")
		headerLines = 7
	} else {
		compact := truncateWidth("OpsCairn · "+meta, contentW, m.caps.utf8)
		if !m.caps.utf8 {
			compact = truncateWidth("OpsCairn - "+meta, contentW, m.caps.utf8)
		}
		b.WriteString(indent)
		if m.caps.color {
			b.WriteString(ansiBoldCyan + "OpsCairn" + ansiReset)
			rest := strings.TrimPrefix(compact, "OpsCairn")
			b.WriteString(ansiDim + rest + ansiReset)
		} else {
			b.WriteString(compact)
		}
		b.WriteString("\r\n\r\n")
		headerLines = 2
	}

	if !m.hasTOTP {
		warn := formatTOTPWarning(m.caps, m.msg, contentW)
		warnLines := strings.Count(warn, "\r\n")
		b.WriteString(warn)
		b.WriteString("\r\n")
		headerLines += warnLines + 1
	}

	// Reserve space for box top(1) + header(1) + divider(1) + bottom(1) + status/hint(2) + breathing(1).
	reserved := headerLines + 7
	visibleRows := rows - reserved
	if visibleRows < 3 {
		visibleRows = 3
	}
	if len(m.filtered) > 0 && visibleRows > len(m.filtered) {
		visibleRows = len(m.filtered)
	}
	m.adjustScroll(visibleRows)

	innerW := contentW - 2
	if innerW < 32 {
		innerW = 32
	}
	if m.mode == modeHelp {
		m.renderHelp(&b, indent, innerW, bc)
		return b.String()
	}
	col := computeColumns(innerW, m.choices, m.caps, m.msg)

	// Top border with title on left and optional scope/filter/count on right.
	titleText := m.msg.BoxTitle
	leftPlain := bc.h + " " + titleText + " "
	rightPlain := ""
	rightStyled := ""
	scopePartPlain := ""
	scopePartStyled := ""
	if m.scope != "" {
		tag := "[" + m.scope + "]"
		scopePartPlain = tag
		scopePartStyled = style(m.caps, ansiCyan, tag)
	}
	if m.mode == modeFilter {
		fText := "/" + label(m.filter) + "_"
		cnt := fmt.Sprintf(" (%d/%d)", len(m.filtered), len(m.choices))
		sep := ""
		if scopePartPlain != "" {
			sep = " "
		}
		rightPlain = " " + scopePartPlain + sep + fText + cnt + " " + bc.h
		rightStyled = " " + scopePartStyled + sep + style(m.caps, ansiBoldCyan, fText) + style(m.caps, ansiDim, cnt) + " " + style(m.caps, ansiDim, bc.h)
	} else if m.filter != "" || m.scope != "" {
		fText := ""
		fStyled := ""
		if m.filter != "" {
			fText = "/" + label(m.filter)
			fStyled = style(m.caps, ansiCyan, fText)
		}
		sep := ""
		if scopePartPlain != "" && fText != "" {
			sep = " "
		}
		cnt := fmt.Sprintf(" (%d/%d)", len(m.filtered), len(m.choices))
		rightPlain = " " + scopePartPlain + sep + fText + cnt + " " + bc.h
		rightStyled = " " + scopePartStyled + sep + fStyled + style(m.caps, ansiDim, cnt) + " " + style(m.caps, ansiDim, bc.h)
	}
	dashCount := innerW - displayWidth(leftPlain) - displayWidth(rightPlain)
	if dashCount < 1 && rightPlain != "" {
		rightPlain = ""
		rightStyled = ""
		dashCount = innerW - displayWidth(leftPlain)
	}
	if dashCount < 0 {
		titleText = truncateWidth(titleText, innerW-3, m.caps.utf8)
		leftPlain = bc.h + " " + titleText + " "
		dashCount = innerW - displayWidth(leftPlain)
		if dashCount < 0 {
			dashCount = 0
		}
	}
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, bc.tl+bc.h+" "))
	b.WriteString(style(m.caps, ansiBold, titleText))
	b.WriteString(style(m.caps, ansiDim, " "+strings.Repeat(bc.h, dashCount)))
	if rightStyled != "" {
		b.WriteString(rightStyled)
	}
	b.WriteString(style(m.caps, ansiDim, bc.tr))
	b.WriteString("\r\n")

	// Table header row.
	gapStr := strings.Repeat(" ", col.gap)
	hdrText := "   " +
		padRightWidth(m.msg.ColRoute, col.routeW, m.caps.utf8) + gapStr +
		padRightWidth(m.msg.ColHost, col.hostW, m.caps.utf8) + gapStr +
		padRightWidth(m.msg.ColChannel, col.chanW, m.caps.utf8) + gapStr +
		padRightWidth(m.msg.ColStatus, col.statusW, m.caps.utf8)
	hdrPad := innerW - displayWidth(hdrText)
	if hdrPad > 0 {
		hdrText += strings.Repeat(" ", hdrPad)
	} else if hdrPad < 0 {
		hdrText = truncateWidth(hdrText, innerW, m.caps.utf8)
	}
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, bc.v))
	b.WriteString(style(m.caps, ansiDim, hdrText))
	b.WriteString(style(m.caps, ansiDim, bc.v))
	b.WriteString("\r\n")

	// Divider.
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, bc.ml+strings.Repeat(bc.h, innerW)+bc.mr))
	b.WriteString("\r\n")

	// Rows.
	if len(m.filtered) == 0 {
		emptyMsg := m.msg.EmptyTargets
		if len(m.choices) > 0 {
			emptyMsg = m.msg.EmptyFiltered
		}
		line := "   " + padRightWidth(emptyMsg, innerW-3, m.caps.utf8)
		b.WriteString(indent)
		b.WriteString(style(m.caps, ansiDim, bc.v))
		b.WriteString(style(m.caps, ansiDim, line))
		b.WriteString(style(m.caps, ansiDim, bc.v))
		b.WriteString("\r\n")
	} else {
		end := m.scroll + visibleRows
		if end > len(m.filtered) {
			end = len(m.filtered)
		}
		for i := m.scroll; i < end; i++ {
			t := m.filtered[i]
			selected := i == m.cursor
			route := padRightWidth(targetRoute(t), col.routeW, m.caps.utf8)
			host := padRightWidth(strings.TrimSpace(label(t.HostName)), col.hostW, m.caps.utf8)
			chRaw := targetChannel(t)
			if !m.caps.utf8 {
				chRaw = targetChannelASCII(t)
			}
			ch := padRightWidth(chRaw, col.chanW, m.caps.utf8)
			statusPlain, statusColored, statusDim := formatStatusBadge(t, m.caps, m.msg)
			statusPad := col.statusW - displayWidth(statusPlain)
			if statusPad < 0 {
				statusPad = 0
			}
			plainTailW := 3 + col.routeW + col.gap + col.hostW + col.gap + col.chanW + col.gap + displayWidth(statusPlain) + statusPad
			trailing := innerW - plainTailW
			if trailing < 0 {
				trailing = 0
			}
			b.WriteString(indent)
			b.WriteString(style(m.caps, ansiDim, bc.v))
			if selected {
				rowPlain := " > " + route + gapStr + host + gapStr + ch + gapStr + statusPlain + strings.Repeat(" ", statusPad+trailing)
				b.WriteString(style(m.caps, ansiSelRow, rowPlain))
			} else if statusDim {
				rowPlain := "   " + route + gapStr + host + gapStr + ch + gapStr + statusPlain + strings.Repeat(" ", statusPad+trailing)
				b.WriteString(style(m.caps, ansiDim, rowPlain))
			} else {
				b.WriteString("   " + route + gapStr + host + gapStr + ch + gapStr)
				b.WriteString(statusColored)
				b.WriteString(strings.Repeat(" ", statusPad+trailing))
			}
			b.WriteString(style(m.caps, ansiDim, bc.v))
			b.WriteString("\r\n")
		}
	}

	// Bottom border with page range.
	pageText := ""
	if len(m.filtered) > 0 {
		end := m.scroll + visibleRows
		if end > len(m.filtered) {
			end = len(m.filtered)
		}
		pageText = fmt.Sprintf(m.msg.PageRange, m.scroll+1, end, len(m.filtered))
	} else {
		pageText = fmt.Sprintf("0 / %d", len(m.choices))
	}
	pagePart := " " + pageText + " " + bc.h
	botDashes := innerW - displayWidth(pagePart)
	if botDashes < 1 {
		botDashes = 0
		pagePart = ""
	}
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, bc.bl+strings.Repeat(bc.h, botDashes)+pagePart+bc.br))
	b.WriteString("\r\n")

	// Footer: hint line first, then standard Vim command/message line at the very bottom.
	hint := m.msg.HintNormal
	if m.mode == modeFilter {
		hint = m.msg.HintFilter
	} else if m.mode == modeCommand {
		hint = m.msg.HintCommand
	}
	if !m.caps.utf8 {
		hint = strings.ReplaceAll(hint, "↑/↓", "Up/Down")
		hint = strings.ReplaceAll(hint, "·", "-")
		hint = strings.ReplaceAll(hint, "（", "(")
		hint = strings.ReplaceAll(hint, "）", ")")
	}
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, truncateWidth(hint, contentW, m.caps.utf8)))
	b.WriteString("\r\n")
	if m.mode == modeCommand {
		cmdLine := ":" + label(m.cmdBuf)
		b.WriteString(indent)
		b.WriteString(truncateWidth(cmdLine, contentW, m.caps.utf8))
		if m.caps.color {
			b.WriteString(ansiCursorShow)
		}
	} else if m.directBuf != "" {
		prompt := fmt.Sprintf(m.msg.DirectPrompt, m.directBuf)
		b.WriteString(indent)
		b.WriteString(truncateWidth(prompt, contentW, m.caps.utf8))
		if m.caps.color {
			b.WriteString(ansiCursorShow)
		}
	} else if m.statusMsg != "" {
		msgLine := truncateWidth(m.statusMsg, contentW, m.caps.utf8)
		b.WriteString(indent)
		if m.statusErr {
			b.WriteString(style(m.caps, ansiBoldRed, msgLine))
		} else {
			b.WriteString(msgLine)
		}
		b.WriteString("\r\n")
		if m.caps.color {
			b.WriteString(ansiCursorHide)
		}
	} else if m.caps.color {
		b.WriteString(ansiCursorHide)
	}

	return b.String()
}

func (m *menuState) compactFooterLines(rows int) int {
	hasActiveLine := m.mode == modeCommand || m.directBuf != "" || m.statusMsg != ""
	if hasActiveLine && rows >= 6 {
		return 2
	}
	return 1
}

func (m *menuState) compactVisibleRows(rows int) int {
	used := 0
	if rows >= 4 {
		used++
	}
	if !m.hasTOTP && rows >= 5 {
		used++
	}
	used += m.compactFooterLines(rows)
	v := rows - used
	if v < 1 {
		v = 1
	}
	return v
}

func (m *menuState) renderCompact(cols, rows int) string {
	var b strings.Builder
	linesLeft := rows
	if m.mode == modeHelp {
		entries := []string{
			"OpsCairn · " + m.msg.HelpTitle,
			"j/k gg/G ^D/^U ^F/^B H/M/L",
			"/ filter  : cmd  r refresh",
			":online :offline :agent :ssh",
			":all :noh :c <r> :lang :q",
		}
		for i, line := range entries {
			if i == len(entries)-1 || linesLeft == 1 {
				b.WriteString(style(m.caps, ansiDim, truncateWidth(m.msg.HintHelp, cols, m.caps.utf8)))
				b.WriteString("\r\n")
				break
			}
			b.WriteString(truncateWidth(line, cols, m.caps.utf8))
			b.WriteString("\r\n")
			linesLeft--
		}
		if m.caps.color {
			b.WriteString(ansiCursorHide)
		}
		return b.String()
	}

	if rows >= 4 {
		hdr := "OpsCairn"
		if cols >= 18 {
			hdr += " · " + label(m.username)
		}
		if m.scope != "" && cols >= 26 {
			hdr += " [" + m.scope + "]"
		}
		if m.filter != "" && cols >= 26 {
			hdr += " /" + label(m.filter)
		}
		b.WriteString(style(m.caps, ansiBoldCyan, truncateWidth(hdr, cols, m.caps.utf8)))
		b.WriteString("\r\n")
	}
	if !m.hasTOTP && rows >= 5 {
		warn := "[!] " + m.msg.TOTPWarning
		b.WriteString(style(m.caps, ansiYellow, truncateWidth(warn, cols, m.caps.utf8)))
		b.WriteString("\r\n")
	}

	visibleRows := m.compactVisibleRows(rows)
	m.adjustScroll(visibleRows)
	if len(m.filtered) == 0 {
		emptyMsg := m.msg.EmptyTargets
		if len(m.choices) > 0 {
			emptyMsg = m.msg.EmptyFiltered
		}
		b.WriteString(style(m.caps, ansiDim, truncateWidth(emptyMsg, cols, m.caps.utf8)))
		b.WriteString("\r\n")
	} else {
		end := m.scroll + visibleRows
		if end > len(m.filtered) {
			end = len(m.filtered)
		}
		for i := m.scroll; i < end; i++ {
			t := m.filtered[i]
			selected := i == m.cursor
			marker := "  "
			if selected {
				marker = "> "
			}
			line := marker + targetRoute(t) + " " + strings.TrimSpace(label(t.HostName))
			if selected {
				b.WriteString(style(m.caps, ansiSelRow, padRightWidth(line, cols, m.caps.utf8)))
			} else if t.Availability == "offline" || t.Availability == "unavailable" {
				b.WriteString(style(m.caps, ansiDim, truncateWidth(line, cols, m.caps.utf8)))
			} else {
				b.WriteString(truncateWidth(line, cols, m.caps.utf8))
			}
			b.WriteString("\r\n")
		}
	}

	hint := m.msg.HintNormal
	if m.mode == modeFilter {
		hint = m.msg.HintFilter
	} else if m.mode == modeCommand {
		hint = m.msg.HintCommand
	}
	footerLines := m.compactFooterLines(rows)
	if m.mode == modeCommand {
		if footerLines == 2 {
			b.WriteString(style(m.caps, ansiDim, truncateWidth(hint, cols, m.caps.utf8)))
			b.WriteString("\r\n")
		}
		b.WriteString(truncateWidth(":"+label(m.cmdBuf), cols, m.caps.utf8))
		if m.caps.color {
			b.WriteString(ansiCursorShow)
		}
	} else if m.directBuf != "" {
		if footerLines == 2 {
			b.WriteString(style(m.caps, ansiDim, truncateWidth(hint, cols, m.caps.utf8)))
			b.WriteString("\r\n")
		}
		b.WriteString(truncateWidth(fmt.Sprintf(m.msg.DirectPrompt, m.directBuf), cols, m.caps.utf8))
		if m.caps.color {
			b.WriteString(ansiCursorShow)
		}
	} else if m.statusMsg != "" {
		if footerLines == 2 {
			b.WriteString(style(m.caps, ansiDim, truncateWidth(hint, cols, m.caps.utf8)))
			b.WriteString("\r\n")
		}
		msgLine := truncateWidth(m.statusMsg, cols, m.caps.utf8)
		if m.statusErr {
			b.WriteString(style(m.caps, ansiBoldRed, msgLine))
		} else {
			b.WriteString(msgLine)
		}
		b.WriteString("\r\n")
		if m.caps.color {
			b.WriteString(ansiCursorHide)
		}
	} else {
		b.WriteString(style(m.caps, ansiDim, truncateWidth(hint, cols, m.caps.utf8)))
		b.WriteString("\r\n")
		if m.caps.color {
			b.WriteString(ansiCursorHide)
		}
	}
	return b.String()
}

func (m *menuState) renderHelp(b *strings.Builder, indent string, innerW int, bc boxChars) {
	titleText := m.msg.HelpTitle
	leftPlain := bc.h + " " + titleText + " "
	dashCount := innerW - displayWidth(leftPlain)
	if dashCount < 0 {
		titleText = truncateWidth(titleText, innerW-3, m.caps.utf8)
		leftPlain = bc.h + " " + titleText + " "
		dashCount = innerW - displayWidth(leftPlain)
		if dashCount < 0 {
			dashCount = 0
		}
	}
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, bc.tl+bc.h+" "))
	b.WriteString(style(m.caps, ansiBold, titleText))
	b.WriteString(style(m.caps, ansiDim, " "+strings.Repeat(bc.h, dashCount)+bc.tr))
	b.WriteString("\r\n")

	rows := []struct{ key, desc string }{
		{"j/k  ↑/↓", "move cursor"},
		{"gg / G", "top / bottom"},
		{"Ctrl+D / Ctrl+U", "half-page down / up"},
		{"Ctrl+F / Ctrl+B", "full-page down / up"},
		{"H / M / L", "screen top / mid / bottom"},
		{"Enter / 001+01", "connect selected or direct route"},
		{"/  :  r  q", "filter / command / refresh / quit"},
		{"", ""},
		{":online  :offline", "filter by availability"},
		{":agent   :ssh", "filter by transport"},
		{":all  :noh  :clear", "reset filter & scope"},
		{":f <query>", "filter text"},
		{":c <route|host>", "connect directly (or :001+01)"},
		{":lang <locale>", "zh|zh-TW|en|ja|ko|es|pt|fr|de"},
		{":r  :help  :q", "refresh / help / quit"},
	}
	keyW := 19
	if innerW < 46 {
		keyW = 14
	}
	descW := innerW - 3 - keyW - 2
	if descW < 8 {
		descW = 8
	}
	for _, row := range rows {
		if row.key == "" && row.desc == "" {
			b.WriteString(indent)
			b.WriteString(style(m.caps, ansiDim, bc.ml+strings.Repeat(bc.h, innerW)+bc.mr))
			b.WriteString("\r\n")
			continue
		}
		k := padRightWidth(row.key, keyW, m.caps.utf8)
		d := padRightWidth(row.desc, descW, m.caps.utf8)
		lineW := 3 + keyW + 2 + descW
		pad := innerW - lineW
		if pad < 0 {
			pad = 0
		}
		if !m.caps.utf8 {
			k = strings.ReplaceAll(k, "↑/↓", "U/D")
		}
		b.WriteString(indent)
		b.WriteString(style(m.caps, ansiDim, bc.v))
		b.WriteString("   " + style(m.caps, ansiBoldCyan, k) + "  " + d + strings.Repeat(" ", pad))
		b.WriteString(style(m.caps, ansiDim, bc.v))
		b.WriteString("\r\n")
	}

	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, bc.bl+strings.Repeat(bc.h, innerW)+bc.br))
	b.WriteString("\r\n")

	hint := m.msg.HintHelp
	b.WriteString(indent)
	b.WriteString(style(m.caps, ansiDim, truncateWidth(hint, innerW+2, m.caps.utf8)))
	b.WriteString("\r\n")
	if m.caps.color {
		b.WriteString(ansiCursorHide)
	}
}

type keyKind int

const (
	keyRune keyKind = iota
	keyEnter
	keyBackspace
	keyEsc
	keyUp
	keyDown
	keyLeft
	keyRight
	keyHome
	keyEnd
	keyPgUp
	keyPgDn
	keyCtrlC
	keyCtrlD
	keyCtrlB
	keyCtrlF
	keyCtrlU
	keyTab
	keyIgnore
)

type keyEvent struct {
	kind keyKind
	r    rune
}

const (
	escSequenceTimeout     = 50 * time.Millisecond
	partialSequenceTimeout = 200 * time.Millisecond
)

type parseState int

const (
	parseNormal parseState = iota
	parseUTF8
	parseEsc
	parseCSI
	parseSS3
)

type keyParser struct {
	state    parseState
	utf8Buf  []byte
	csiParam []byte
	skipLF   bool
}

func (kp *keyParser) feed(b byte, buffered int) ([]keyEvent, bool) {
	switch kp.state {
	case parseUTF8:
		kp.utf8Buf = append(kp.utf8Buf, b)
		if !utf8.FullRune(kp.utf8Buf) && len(kp.utf8Buf) < 4 {
			return nil, true
		}
		r, _ := utf8.DecodeRune(kp.utf8Buf)
		kp.utf8Buf = kp.utf8Buf[:0]
		kp.state = parseNormal
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return []keyEvent{{kind: keyIgnore}}, false
		}
		return []keyEvent{{kind: keyRune, r: r}}, false
	case parseEsc:
		switch b {
		case '[':
			kp.state = parseCSI
			kp.csiParam = kp.csiParam[:0]
			return nil, true
		case 'O':
			kp.state = parseSS3
			return nil, true
		default:
			kp.state = parseNormal
			rest, needMore := kp.feed(b, buffered)
			events := make([]keyEvent, 0, 1+len(rest))
			events = append(events, keyEvent{kind: keyEsc})
			events = append(events, rest...)
			return events, needMore
		}
	case parseCSI:
		if b >= 0x40 && b <= 0x7e {
			ev := decodeCSI(string(kp.csiParam), b)
			kp.csiParam = kp.csiParam[:0]
			kp.state = parseNormal
			return []keyEvent{ev}, false
		}
		if len(kp.csiParam) < 16 {
			kp.csiParam = append(kp.csiParam, b)
			return nil, true
		}
		kp.csiParam = kp.csiParam[:0]
		kp.state = parseNormal
		return []keyEvent{{kind: keyIgnore}}, false
	case parseSS3:
		kp.state = parseNormal
		switch b {
		case 'A':
			return []keyEvent{{kind: keyUp}}, false
		case 'B':
			return []keyEvent{{kind: keyDown}}, false
		case 'C':
			return []keyEvent{{kind: keyRight}}, false
		case 'D':
			return []keyEvent{{kind: keyLeft}}, false
		case 'H':
			return []keyEvent{{kind: keyHome}}, false
		case 'F':
			return []keyEvent{{kind: keyEnd}}, false
		default:
			return []keyEvent{{kind: keyIgnore}}, false
		}
	default:
		if kp.skipLF {
			kp.skipLF = false
			if b == '\n' {
				return nil, false
			}
		}
		switch b {
		case '\r':
			kp.skipLF = true
			return []keyEvent{{kind: keyEnter}}, false
		case '\n':
			return []keyEvent{{kind: keyEnter}}, false
		case '\t':
			return []keyEvent{{kind: keyTab}}, false
		case 2:
			return []keyEvent{{kind: keyCtrlB}}, false
		case 3:
			return []keyEvent{{kind: keyCtrlC}}, false
		case 4:
			return []keyEvent{{kind: keyCtrlD}}, false
		case 6:
			return []keyEvent{{kind: keyCtrlF}}, false
		case 21:
			return []keyEvent{{kind: keyCtrlU}}, false
		case '\b', 127:
			return []keyEvent{{kind: keyBackspace}}, false
		case 0x1b:
			kp.state = parseEsc
			return nil, true
		default:
			if b >= 0x20 && b <= 0x7e {
				return []keyEvent{{kind: keyRune, r: rune(b)}}, false
			}
			if b >= 0xc0 {
				kp.utf8Buf = append(kp.utf8Buf[:0], b)
				kp.state = parseUTF8
				return nil, true
			}
			return []keyEvent{{kind: keyIgnore}}, false
		}
	}
}

func (kp *keyParser) flushTimeout() (keyEvent, bool) {
	kp.skipLF = false
	switch kp.state {
	case parseEsc:
		kp.state = parseNormal
		return keyEvent{kind: keyEsc}, true
	case parseCSI, parseSS3, parseUTF8:
		kp.state = parseNormal
		kp.csiParam = kp.csiParam[:0]
		kp.utf8Buf = kp.utf8Buf[:0]
		return keyEvent{kind: keyIgnore}, false
	default:
		return keyEvent{}, false
	}
}

func (kp *keyParser) timeout() time.Duration {
	if kp.state == parseEsc {
		return escSequenceTimeout
	}
	return partialSequenceTimeout
}

func decodeCSI(param string, final byte) keyEvent {
	switch final {
	case 'A':
		return keyEvent{kind: keyUp}
	case 'B':
		return keyEvent{kind: keyDown}
	case 'C':
		return keyEvent{kind: keyRight}
	case 'D':
		return keyEvent{kind: keyLeft}
	case 'H':
		return keyEvent{kind: keyHome}
	case 'F':
		return keyEvent{kind: keyEnd}
	case '~':
		switch param {
		case "1", "7":
			return keyEvent{kind: keyHome}
		case "4", "8":
			return keyEvent{kind: keyEnd}
		case "5":
			return keyEvent{kind: keyPgUp}
		case "6":
			return keyEvent{kind: keyPgDn}
		}
	}
	return keyEvent{kind: keyIgnore}
}

type byteResult struct {
	b        byte
	buffered int
	err      error
}

// startByteReader only reads from r when requested via want. Closing stop
// exits the goroutine cleanly once the final key has been processed, ensuring
// zero bytes are ever stolen from r before handoff to the remote PTY.
func startByteReader(r *bufio.Reader) (want chan struct{}, got chan byteResult, stop chan struct{}) {
	want = make(chan struct{})
	got = make(chan byteResult)
	stop = make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case _, ok := <-want:
				if !ok {
					return
				}
				b, err := r.ReadByte()
				res := byteResult{b: b, buffered: r.Buffered(), err: err}
				select {
				case got <- res:
				case <-stop:
					return
				}
			}
		}
	}()
	return want, got, stop
}

func popLastRune(s string) string {
	if s == "" {
		return ""
	}
	_, sz := utf8.DecodeLastRuneInString(s)
	return s[:len(s)-sz]
}

func matchDirectTarget(username, input string, choices []Target) (found *Target, ambiguous bool) {
	wanted, err := ParseLogin(username + "+" + input)
	if err != nil {
		return nil, false
	}
	for i := range choices {
		t := &choices[i]
		if wanted.Host == t.Host && (wanted.Connection == 0 || wanted.Connection == t.Number) {
			if found != nil {
				return nil, true
			}
			found = t
		}
	}
	return found, false
}

func (m *menuState) pageSize() int {
	cols := int(m.window.Cols)
	rows := int(m.window.Rows)
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	if cols < 36 || rows < 10 {
		return m.compactVisibleRows(rows)
	}
	reserved := 9
	if cols >= 52 && rows >= 18 {
		reserved = 14
	}
	if !m.hasTOTP {
		reserved += 3
	}
	p := rows - reserved
	if p < 3 {
		p = 3
	}
	return p
}

type selectorCallbacks struct {
	username      string
	method        string
	hasTOTP       bool
	choices       func(context.Context) ([]Target, error)
	bind          func(context.Context, Target) error
	checkIdentity func(context.Context) error
	touch         func()
	deny          func()
}

var vimCommands = []string{
	"agent", "all", "clear", "connect", "filter", "help", "lang", "noh", "offline", "online", "quit", "refresh", "ssh",
}

var vimLangChoices = []string{
	"zh-CN", "zh-TW", "en-US", "ja-JP", "ko-KR", "es-ES", "pt-BR", "fr-FR", "de-DE",
}

func isRouteSyntax(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && r != '+' {
			return false
		}
	}
	return true
}

func findTargetByArg(username, arg string, choices []Target) (found *Target, ambiguous bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return nil, false
	}
	if isRouteSyntax(arg) {
		return matchDirectTarget(username, arg, choices)
	}
	lower := strings.ToLower(arg)
	// Exact hostname match first.
	var exact *Target
	exactCount := 0
	for i := range choices {
		if strings.ToLower(strings.TrimSpace(label(choices[i].HostName))) == lower {
			exact = &choices[i]
			exactCount++
		}
	}
	if exactCount == 1 {
		return exact, false
	}
	if exactCount > 1 {
		return nil, true
	}
	// Unique substring hostname match.
	var sub *Target
	subCount := 0
	for i := range choices {
		if strings.Contains(strings.ToLower(label(choices[i].HostName)), lower) {
			sub = &choices[i]
			subCount++
		}
	}
	if subCount == 1 {
		return sub, false
	}
	if subCount > 1 {
		return nil, true
	}
	return nil, false
}

func completeCommand(input string, idx int) (string, bool) {
	if strings.HasPrefix(input, "lang ") {
		prefix := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(input, "lang ")))
		var matches []string
		for _, loc := range vimLangChoices {
			if strings.HasPrefix(strings.ToLower(loc), prefix) {
				matches = append(matches, "lang "+loc)
			}
		}
		if len(matches) == 0 {
			return input, false
		}
		return matches[idx%len(matches)], true
	}
	if strings.Contains(input, " ") {
		return input, false
	}
	prefix := strings.ToLower(strings.TrimSpace(input))
	var matches []string
	for _, cmd := range vimCommands {
		if strings.HasPrefix(cmd, prefix) {
			matches = append(matches, cmd)
		}
	}
	if len(matches) == 0 {
		return input, false
	}
	return matches[idx%len(matches)], true
}

func (m *menuState) visibleRowCount() int {
	n := m.pageSize()
	if len(m.filtered) > 0 && n > len(m.filtered) {
		n = len(m.filtered)
	}
	return n
}

func (p *peer) selectRoute(ctx context.Context, r *bufio.Reader, w io.Writer, window *size, changes <-chan size, caps termCaps, msg *termMessages) error {
	return runSelector(ctx, r, w, window, changes, caps, msg, selectorCallbacks{
		username:      p.Username,
		method:        p.method,
		hasTOTP:       p.HasTOTP,
		choices:       p.choices,
		bind:          p.bind,
		checkIdentity: p.checkIdentity,
		touch:         p.touch,
		deny:          func() { p.record("ssh_gateway.deny", "denied", "selection") },
	})
}

func runSelector(ctx context.Context, r *bufio.Reader, w io.Writer, window *size, changes <-chan size, caps termCaps, msg *termMessages, cb selectorCallbacks) error {
	fetch, cancel := context.WithTimeout(ctx, 4*time.Second)
	choices, err := cb.choices(fetch)
	cancel()
	if err != nil {
		return err
	}

	m := &menuState{
		username: cb.username,
		method:   cb.method,
		hasTOTP:  cb.hasTOTP,
		choices:  choices,
		window:   *window,
		caps:     caps,
		msg:      *msg,
	}
	m.applyFilter(nil)

	if caps.color {
		if _, err := io.WriteString(w, ansiAltEnter); err != nil {
			return err
		}
		defer func() { _, _ = io.WriteString(w, ansiAltExit) }()
	}

	draw := func() error {
		frame := m.render()
		if caps.color {
			frame = ansiClearHome + frame
		} else {
			frame = "\r\n" + frame
		}
		_, err := io.WriteString(w, frame)
		return err
	}

	if err := draw(); err != nil {
		return err
	}

	want, got, stop := startByteReader(r)
	defer close(stop)
	var parser keyParser
	var escTimer *time.Timer
	var escTimerCh <-chan time.Time
	stopEscTimer := func() {
		if escTimer != nil {
			if !escTimer.Stop() {
				select {
				case <-escTimer.C:
				default:
				}
			}
			escTimer = nil
		}
		escTimerCh = nil
	}
	defer stopEscTimer()
	startEscTimer := func(d time.Duration) {
		stopEscTimer()
		escTimer = time.NewTimer(d)
		escTimerCh = escTimer.C
	}

	refresh := func(showMsg bool) {
		keep := m.selectedTarget()
		rc, rcancel := context.WithTimeout(ctx, 4*time.Second)
		fresh, rerr := cb.choices(rc)
		rcancel()
		if rerr != nil {
			m.statusMsg = m.msg.MsgRefreshFail
			m.statusErr = true
			return
		}
		m.choices = fresh
		m.applyFilter(keep)
		if showMsg {
			m.statusMsg = m.msg.MsgRefreshed
			m.statusErr = false
		}
	}

	tryConnect := func(t *Target) (connected bool, fatal error) {
		if t == nil {
			m.statusMsg = m.msg.MsgInvalidRoute
			m.statusErr = true
			return false, nil
		}
		if t.Availability == "offline" {
			m.statusMsg = m.msg.MsgOffline
			m.statusErr = true
			return false, nil
		}
		if t.Availability == "unavailable" || t.Binding == "" {
			m.statusMsg = m.msg.MsgUnavailable
			m.statusErr = true
			return false, nil
		}
		bindCtx, bcancel := context.WithTimeout(ctx, 4*time.Second)
		err := cb.bind(bindCtx, *t)
		bcancel()
		if err != nil {
			idCtx, icancel := context.WithTimeout(ctx, 3*time.Second)
			idErr := cb.checkIdentity(idCtx)
			icancel()
			if idErr != nil {
				cb.deny()
				return false, idErr
			}
			refresh(false)
			m.statusMsg = m.msg.MsgAccessChg
			m.statusErr = true
			cb.deny()
			return false, nil
		}
		return true, nil
	}

	execCommand := func(raw string) (connected bool, fatal error) {
		line := strings.TrimSpace(raw)
		if line == "" {
			return false, nil
		}
		if isRouteSyntax(line) {
			chosen, ambiguous := matchDirectTarget(cb.username, line, m.choices)
			if ambiguous {
				m.statusMsg = m.msg.MsgAmbiguous
				m.statusErr = true
				return false, nil
			}
			return tryConnect(chosen)
		}
		cmd, rest, _ := strings.Cut(line, " ")
		cmd = strings.ToLower(cmd)
		rest = strings.TrimSpace(rest)
		switch cmd {
		case "q", "quit", "q!", "wq", "exit":
			return false, errUserQuit
		case "online", "offline", "agent", "ssh":
			m.scope = cmd
			m.cursor = 0
			m.scroll = 0
			m.statusMsg = ""
			m.applyFilter(nil)
		case "all", "clear", "noh", "nohlsearch":
			m.scope = ""
			m.filter = ""
			m.cursor = 0
			m.scroll = 0
			m.statusMsg = ""
			m.applyFilter(nil)
		case "f", "filter":
			m.filter = rest
			m.cursor = 0
			m.scroll = 0
			m.statusMsg = ""
			m.applyFilter(nil)
		case "r", "refresh":
			refresh(true)
		case "h", "help", "?":
			m.mode = modeHelp
			m.statusMsg = ""
		case "lang":
			loc := resolveLangArg(rest)
			if loc == "" {
				m.statusMsg = m.msg.MsgLangUsage
				m.statusErr = true
				return false, nil
			}
			m.msg = messagesFor(loc)
			*msg = m.msg
			m.statusMsg = fmt.Sprintf(m.msg.MsgLangChanged, loc)
			m.statusErr = false
		case "c", "connect", "open":
			chosen, ambiguous := findTargetByArg(cb.username, rest, m.choices)
			if ambiguous {
				m.statusMsg = m.msg.MsgAmbiguous
				m.statusErr = true
				return false, nil
			}
			return tryConnect(chosen)
		default:
			m.statusMsg = fmt.Sprintf(m.msg.MsgUnknownCmd, cmd)
			m.statusErr = true
		}
		return false, nil
	}

	clampCursor := func() {
		if len(m.filtered) == 0 {
			m.cursor = 0
			return
		}
		if m.cursor < 0 {
			m.cursor = 0
		}
		if m.cursor >= len(m.filtered) {
			m.cursor = len(m.filtered) - 1
		}
	}

	handleEvent := func(ev keyEvent) (done bool, ret error) {
		cb.touch()
		if ev.kind == keyCtrlC {
			return true, errUserQuit
		}

		if m.mode == modeHelp {
			switch ev.kind {
			case keyEsc, keyEnter:
				m.mode = modeNormal
			case keyRune:
				if ev.r == 'q' || ev.r == 'Q' {
					m.mode = modeNormal
				}
			}
			return false, draw()
		}

		if m.mode == modeCommand {
			if ev.kind != keyTab {
				m.tabBase = ""
				m.tabIdx = 0
			}
			switch ev.kind {
			case keyEsc:
				m.mode = modeNormal
				m.cmdBuf = ""
			case keyCtrlU:
				m.cmdBuf = ""
			case keyBackspace:
				if m.cmdBuf == "" {
					m.mode = modeNormal
				} else {
					m.cmdBuf = popLastRune(m.cmdBuf)
				}
			case keyTab:
				if m.tabBase == "" {
					m.tabBase = m.cmdBuf
					m.tabIdx = 0
				}
				if next, ok := completeCommand(m.tabBase, m.tabIdx); ok {
					m.cmdBuf = next
					m.tabIdx++
				}
			case keyEnter:
				cmdLine := m.cmdBuf
				m.cmdBuf = ""
				m.mode = modeNormal
				connected, fatal := execCommand(cmdLine)
				if fatal != nil {
					return true, fatal
				}
				if connected {
					return true, nil
				}
			case keyRune:
				if utf8.RuneCountInString(m.cmdBuf) < 64 {
					m.cmdBuf += string(ev.r)
				}
			}
			return false, draw()
		}

		if m.mode == modeFilter {
			switch ev.kind {
			case keyUp:
				m.cursor--
				clampCursor()
			case keyDown:
				m.cursor++
				clampCursor()
			case keyPgUp:
				m.cursor -= m.pageSize()
				clampCursor()
			case keyPgDn:
				m.cursor += m.pageSize()
				clampCursor()
			case keyCtrlU:
				m.filter = ""
				m.cursor = 0
				m.applyFilter(nil)
			case keyEnter:
				m.mode = modeNormal
			case keyEsc:
				m.filter = ""
				m.mode = modeNormal
				m.applyFilter(nil)
			case keyBackspace:
				if m.filter == "" {
					m.mode = modeNormal
				} else {
					m.filter = popLastRune(m.filter)
					m.cursor = 0
					m.applyFilter(nil)
				}
			case keyRune:
				if utf8.RuneCountInString(m.filter) < 64 {
					m.filter += string(ev.r)
					m.cursor = 0
					m.applyFilter(nil)
				}
			}
			return false, draw()
		}

		// modeNormal
		if !(ev.kind == keyRune && ev.r == 'g') {
			m.pendingG = false
		}
		half := m.pageSize() / 2
		if half < 1 {
			half = 1
		}
		switch ev.kind {
		case keyUp:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor--
			clampCursor()
		case keyDown:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor++
			clampCursor()
		case keyHome:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor = 0
		case keyEnd:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor = len(m.filtered) - 1
			clampCursor()
		case keyPgUp, keyCtrlB:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor -= m.pageSize()
			clampCursor()
		case keyPgDn, keyCtrlF:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor += m.pageSize()
			clampCursor()
		case keyCtrlU:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor -= half
			clampCursor()
		case keyCtrlD:
			m.directBuf = ""
			m.statusMsg = ""
			m.cursor += half
			clampCursor()
		case keyEsc:
			if m.directBuf != "" {
				m.directBuf = ""
			} else if m.filter != "" || m.scope != "" {
				m.filter = ""
				m.scope = ""
				m.cursor = 0
				m.scroll = 0
				m.applyFilter(nil)
			}
			m.statusMsg = ""
		case keyBackspace:
			if m.directBuf != "" {
				m.directBuf = popLastRune(m.directBuf)
			}
		case keyEnter:
			var chosen *Target
			if m.directBuf != "" {
				var ambiguous bool
				chosen, ambiguous = matchDirectTarget(cb.username, m.directBuf, m.choices)
				m.directBuf = ""
				if ambiguous {
					m.statusMsg = m.msg.MsgAmbiguous
					m.statusErr = true
					return false, draw()
				}
			} else {
				chosen = m.selectedTarget()
			}
			connected, fatal := tryConnect(chosen)
			if fatal != nil {
				return true, fatal
			}
			if connected {
				return true, nil
			}
		case keyRune:
			switch ev.r {
			case '/':
				m.directBuf = ""
				m.statusMsg = ""
				m.mode = modeFilter
			case ':':
				m.directBuf = ""
				m.statusMsg = ""
				m.cmdBuf = ""
				m.tabBase = ""
				m.tabIdx = 0
				m.mode = modeCommand
			case 'g':
				m.directBuf = ""
				m.statusMsg = ""
				if m.pendingG {
					m.pendingG = false
					m.cursor = 0
				} else {
					m.pendingG = true
				}
			case 'G':
				m.directBuf = ""
				m.statusMsg = ""
				m.cursor = len(m.filtered) - 1
				clampCursor()
			case 'H':
				m.directBuf = ""
				m.statusMsg = ""
				m.cursor = m.scroll
				clampCursor()
			case 'M':
				m.directBuf = ""
				m.statusMsg = ""
				vis := m.visibleRowCount()
				m.cursor = m.scroll + vis/2
				clampCursor()
			case 'L':
				m.directBuf = ""
				m.statusMsg = ""
				vis := m.visibleRowCount()
				m.cursor = m.scroll + vis - 1
				clampCursor()
			case 'k':
				m.directBuf = ""
				m.statusMsg = ""
				m.cursor--
				clampCursor()
			case 'j':
				m.directBuf = ""
				m.statusMsg = ""
				m.cursor++
				clampCursor()
			case 'q', 'Q':
				if m.directBuf == "" {
					return true, errUserQuit
				}
			case 'r', 'R':
				if m.directBuf == "" {
					refresh(true)
				}
			default:
				if (ev.r >= '0' && ev.r <= '9') || ev.r == '+' {
					if len(m.directBuf) < 32 {
						m.directBuf += string(ev.r)
						m.statusMsg = ""
					}
				}
			}
		}
		return false, draw()
	}

	inFlight := false
	for {
		if !inFlight {
			select {
			case want <- struct{}{}:
				inFlight = true
			case win := <-changes:
				m.window = win
				*window = win
				if err := draw(); err != nil {
					return err
				}
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		select {
		case res := <-got:
			inFlight = false
			stopEscTimer()
			if res.err != nil {
				return res.err
			}
			events, needMore := parser.feed(res.b, res.buffered)
			for _, ev := range events {
				done, ret := handleEvent(ev)
				if done || ret != nil {
					return ret
				}
			}
			if needMore && res.buffered == 0 {
				startEscTimer(parser.timeout())
			}
		case <-escTimerCh:
			escTimer = nil
			escTimerCh = nil
			if ev, ok := parser.flushTimeout(); ok {
				done, ret := handleEvent(ev)
				if done || ret != nil {
					return ret
				}
			}
		case win := <-changes:
			m.window = win
			*window = win
			if err := draw(); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
