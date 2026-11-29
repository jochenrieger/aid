package adapters

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/collect"
	"github.com/jochenrieger/aid/internal/model"
)

const LaunchdMaxRuntimeRows = 4096
const LaunchdMaxRuntimeLine = 4096

type LaunchdListRow struct {
	Label    string
	PID      *int
	LastExit int32
}
type LaunchdDisabledRow struct {
	Label    string
	Disabled bool
}
type LaunchdListObservation struct {
	Availability model.Availability
	Complete     bool
	Rows         []LaunchdListRow
	Issues       []string
}
type LaunchdDisabledObservation struct {
	Availability model.Availability
	Complete     bool
	Rows         []LaunchdDisabledRow
	Issues       []string
	Grammar      string
}

func launchdLines(ctx context.Context, answer collect.CommandResult, finalNewline bool) ([]string, string) {
	if ctx.Err() != nil {
		return nil, "launchd-runtime-canceled"
	}
	if answer.Code != "" || answer.ExitCode != 0 {
		return nil, "launchd-runtime-command-unavailable"
	}
	if len(answer.Stdout) > collect.MaxStdout || len(answer.Stderr) > collect.MaxStderr {
		return nil, "launchd-runtime-output-limit"
	}
	if len(answer.Stdout) == 0 || !utf8.Valid(answer.Stdout) || (finalNewline && answer.Stdout[len(answer.Stdout)-1] != '\n') {
		return nil, "launchd-runtime-format-invalid"
	}
	scanner := bufio.NewScanner(bytes.NewReader(answer.Stdout))
	scanner.Buffer(make([]byte, 1024), LaunchdMaxRuntimeLine+2)
	// Preserve label bytes. ScanLines would silently remove a literal final CR.
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	lines := []string{}
	crlf := false
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, "launchd-runtime-canceled"
		}
		line := scanner.Text()
		if len(lines) == 0 {
			crlf = strings.HasSuffix(line, "\r")
		}
		if strings.HasSuffix(line, "\r") != crlf {
			return nil, "launchd-runtime-format-invalid"
		}
		if crlf {
			line = strings.TrimSuffix(line, "\r")
		}
		if len(line) > LaunchdMaxRuntimeLine {
			return nil, "launchd-runtime-line-limit"
		}
		lines = append(lines, line)
		if len(lines) > LaunchdMaxRuntimeRows+2 {
			return nil, "launchd-runtime-row-limit"
		}
	}
	if scanner.Err() != nil {
		return nil, "launchd-runtime-line-limit"
	}
	if ctx.Err() != nil {
		return nil, "launchd-runtime-canceled"
	}
	return lines, ""
}
func launchdRuntimeLabel(s string) bool {
	return s != "" && len(s) <= LaunchdMaxLabelBytes && utf8.ValidString(s)
}
func launchdRuntimeInteger(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i, c := range s {
		if (c < '0' || c > '9') && !(i == 0 && c == '-') {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 32)
	return n, err == nil
}
func launchdListColumns(line string) ([]string, bool) {
	parts := strings.Split(line, "\t")
	// Spaces cannot distinguish column padding from literal label bytes.
	// Require the two tab boundaries and preserve the label exactly.
	if len(parts) != 3 {
		return nil, false
	}
	parts[0] = strings.Trim(parts[0], " ")
	parts[1] = strings.Trim(parts[1], " ")
	return parts, launchdRuntimeLabel(parts[2])
}

func ParseLaunchdList(ctx context.Context, answer collect.CommandResult) LaunchdListObservation {
	fail := func(code string) LaunchdListObservation {
		return LaunchdListObservation{Availability: model.Unavailable, Rows: []LaunchdListRow{}, Issues: []string{code}}
	}
	lines, code := launchdLines(ctx, answer, true)
	if code != "" {
		return fail(code)
	}
	if len(lines) == 0 || strings.Join(strings.Fields(lines[0]), " ") != "PID Status Label" {
		return fail("launchd-list-header-invalid")
	}
	if len(lines)-1 > LaunchdMaxRuntimeRows {
		return fail("launchd-runtime-row-limit")
	}
	out := LaunchdListObservation{Availability: model.OK, Complete: true, Rows: []LaunchdListRow{}, Issues: []string{}}
	seen := map[string]bool{}
	ambiguous := map[string]bool{}
	partial := len(answer.Stderr) > 0
	for _, line := range lines[1:] {
		if ctx.Err() != nil {
			return fail("launchd-runtime-canceled")
		}
		fields, ok := launchdListColumns(line)
		if !ok {
			partial = true
			continue
		}
		label := fields[2]
		if seen[label] {
			ambiguous[label] = true
			partial = true
		}
		seen[label] = true
		exit, ok := launchdRuntimeInteger(fields[1])
		if !ok {
			ambiguous[label] = true
			partial = true
			continue
		}
		var pid *int
		if fields[0] != "-" {
			n, valid := launchdRuntimeInteger(fields[0])
			if !valid || n <= 0 {
				ambiguous[label] = true
				partial = true
				continue
			}
			value := int(n)
			pid = &value
		}
		out.Rows = append(out.Rows, LaunchdListRow{Label: label, PID: pid, LastExit: int32(exit)})
	}
	kept := make([]LaunchdListRow, 0, len(out.Rows))
	for _, row := range out.Rows {
		if !ambiguous[row.Label] {
			kept = append(kept, row)
		}
	}
	out.Rows = kept
	if ctx.Err() != nil {
		return fail("launchd-runtime-canceled")
	}
	if partial {
		out.Availability = model.Partial
		out.Complete = false
		out.Issues = []string{"launchd-list-partial"}
	}
	return out
}

func decodeLaunchdDisabledLabel(raw string) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	// encoding/json replaces unpaired UTF-16 surrogates with U+FFFD without error;
	// reject lone surrogates explicitly before unmarshaling valid JSON escapes.
	for i := 1; i < len(raw)-1; {
		if raw[i] != '\\' {
			i++
			continue
		}
		if i+1 >= len(raw)-1 {
			return "", false
		}
		if raw[i+1] != 'u' {
			i += 2
			continue
		}
		if i+6 > len(raw)-1 {
			return "", false
		}
		r1, err := strconv.ParseUint(raw[i+2:i+6], 16, 16)
		if err != nil {
			return "", false
		}
		if r1 >= 0xDC00 && r1 <= 0xDFFF {
			return "", false
		}
		if r1 >= 0xD800 && r1 <= 0xDBFF {
			if i+12 > len(raw)-1 || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return "", false
			}
			r2, err := strconv.ParseUint(raw[i+8:i+12], 16, 16)
			if err != nil || r2 < 0xDC00 || r2 > 0xDFFF {
				return "", false
			}
			i += 12
			continue
		}
		i += 6
	}
	var label string
	if err := json.Unmarshal([]byte(raw), &label); err != nil {
		return "", false
	}
	return label, launchdRuntimeLabel(label)
}

func ParseLaunchdDisabled(ctx context.Context, answer collect.CommandResult) LaunchdDisabledObservation {
	fail := func(code string) LaunchdDisabledObservation {
		return LaunchdDisabledObservation{Availability: model.Unavailable, Rows: []LaunchdDisabledRow{}, Issues: []string{code}}
	}
	lines, code := launchdLines(ctx, answer, false)
	if code != "" {
		return fail(code)
	}
	// launchctl can pad its printed dictionary with blank lines. Ignore only
	// outer ASCII padding after the existing byte, line and stream bounds.
	// Blank or malformed entries inside the dictionary remain partial reads.
	for len(lines) > 0 && strings.Trim(lines[0], " \t\r") == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.Trim(lines[len(lines)-1], " \t\r") == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "disabled services = {" || strings.TrimSpace(lines[len(lines)-1]) != "}" {
		return fail("launchd-disabled-envelope-invalid")
	}
	if len(lines)-2 > LaunchdMaxRuntimeRows {
		return fail("launchd-runtime-row-limit")
	}
	out := LaunchdDisabledObservation{Availability: model.OK, Complete: true, Rows: []LaunchdDisabledRow{}, Issues: []string{}, Grammar: "empty"}
	seen := map[string]bool{}
	ambiguous := map[string]bool{}
	partial := len(answer.Stderr) > 0
	for _, line := range lines[1 : len(lines)-1] {
		if ctx.Err() != nil {
			return fail("launchd-runtime-canceled")
		}
		entry := strings.TrimSpace(line)
		// Locate the closing JSON quote, not an arrow which may belong to a label.
		end := 0
		escaped := false
		if strings.HasPrefix(entry, "\"") {
			for i := 1; i < len(entry); i++ {
				c := entry[i]
				if escaped {
					escaped = false
					continue
				}
				if c == '\\' {
					escaped = true
					continue
				}
				if c == '"' {
					end = i + 1
					break
				}
			}
		}
		if end == 0 {
			partial = true
			continue
		}
		label, ok := decodeLaunchdDisabledLabel(entry[:end])
		if !ok {
			partial = true
			continue
		}
		if seen[label] {
			ambiguous[label] = true
			partial = true
		}
		seen[label] = true
		tail := strings.TrimSpace(entry[end:])
		if !strings.HasPrefix(tail, "=>") {
			ambiguous[label] = true
			partial = true
			continue
		}
		value := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(tail[2:]), ","))
		var disabled bool
		grammar := ""
		switch value {
		case "enabled":
			grammar = "words"
		case "disabled":
			grammar = "words"
			disabled = true
		case "false":
			grammar = "boolean"
		case "true":
			grammar = "boolean"
			disabled = true
		default:
			ambiguous[label] = true
			partial = true
			continue
		}
		if out.Grammar != "empty" && out.Grammar != grammar {
			return fail("launchd-disabled-grammar-invalid")
		}
		out.Grammar = grammar
		out.Rows = append(out.Rows, LaunchdDisabledRow{Label: label, Disabled: disabled})
	}
	kept := make([]LaunchdDisabledRow, 0, len(out.Rows))
	for _, row := range out.Rows {
		if !ambiguous[row.Label] {
			kept = append(kept, row)
		}
	}
	out.Rows = kept
	if ctx.Err() != nil {
		return fail("launchd-runtime-canceled")
	}
	if partial {
		out.Availability = model.Partial
		out.Complete = false
		out.Issues = []string{"launchd-disabled-partial"}
	}
	return out
}
