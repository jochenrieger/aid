package platform

import (
	"bytes"
	"github.com/jochenrieger/aid/internal/model"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// parsePS preserves the escaped argv[0] display literal. It is not a path.
func parsePS(data []byte, id *model.Identity, host string, boot *string, namespace string, uid int64, at time.Time) ([]model.Process, bool) {
	rows := []model.Process{}
	complete := true
	seen := map[int]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			complete = false
			continue
		}
		pid, e1 := strconv.Atoi(fields[0])
		ppid, e2 := strconv.Atoi(fields[1])
		u, e3 := strconv.ParseInt(fields[2], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || pid < 1 || ppid < 0 {
			complete = false
			continue
		}
		start, err := time.ParseInLocation(time.ANSIC, strings.Join(fields[3:8], " "), time.UTC)
		if seen[pid] {
			complete = false
			continue
		}
		seen[pid] = true
		if err != nil {
			complete = false
		}
		if u != uid {
			continue
		}
		// Find the trailing label without collapsing its internal whitespace.
		rest := strings.TrimLeft(line, " \t")
		for i := 0; i < 8; i++ {
			j := strings.IndexAny(rest, " \t")
			if j < 0 {
				rest = ""
				break
			}
			rest = strings.TrimLeft(rest[j:], " \t")
		}
		p := model.Process{SourceID: "native", HostID: host, BootID: boot, PID: pid, PPID: &ppid, UID: u, DisplayLabelProvenance: "ps-comm", ExecutablePathReason: model.Pointer("not-independently-observed"), CWDReason: model.Pointer("not-selected"), ObservedAt: at}
		if err == nil {
			p.StartTime = &start
			p.IdentityAuthoritative = boot != nil
		} else {
			p.StartTimeReason = model.Pointer("invalid-start-time")
			complete = false
		}
		if strings.TrimSpace(rest) == "" {
			p.DisplayLabelReason = model.Pointer("not-reported")
		} else {
			if !utf8.ValidString(rest) {
				complete = false
				rest = strings.ToValidUTF8(rest, "�")
			}
			runes := []rune(rest)
			if len(runes) > 256 {
				runes = runes[:256]
				p.DisplayLabelTruncated = true
			}
			p.DisplayLabel = model.Pointer(string(runes))
		}
		naturalStart := "unknown"
		if p.StartTime != nil {
			naturalStart = p.StartTime.Format(time.RFC3339)
		}
		p.ID = id.ID("process", namespace, strconv.Itoa(pid), naturalStart)
		rows = append(rows, p)
	}
	return rows, complete
}

type socketRecord struct {
	pid                   int
	uid                   int64
	uidKnown              bool
	name, family, address string
	port                  int
}

func parseListeners(data []byte, currentUID int64) ([]socketRecord, bool) {
	out := []socketRecord{}
	valid := true
	var pid int
	var uid int64
	var uidKnown bool
	name := ""
	file, family, address, state := "", "", "", ""
	fileSeen := false
	processSeen := false
	flush := func() {
		if !fileSeen {
			if processSeen {
				valid = false
			}
			return
		}
		if pid < 1 || file == "" || (family != "IPv4" && family != "IPv6") || state != "LISTEN" {
			valid = false
			return
		}
		addr, port, ok := parseAddress(address, family)
		if !ok {
			valid = false
			return
		}
		if !uidKnown {
			valid = false
		}
		if !uidKnown || uid == currentUID {
			out = append(out, socketRecord{pid, uid, uidKnown, name, family, addr, port})
		}
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		value := string(line[1:])
		switch line[0] {
		case 'p':
			flush()
			fileSeen = false
			file, family, address, state = "", "", "", ""
			processSeen = true
			pid, _ = strconv.Atoi(value)
			uid = 0
			uidKnown = false
			name = ""
			if pid < 1 {
				valid = false
			}
		case 'c':
			if !processSeen || fileSeen {
				valid = false
			}
			name = value
		case 'u':
			u, err := strconv.ParseInt(value, 10, 64)
			uid = u
			uidKnown = err == nil
			if !uidKnown || !processSeen || fileSeen {
				valid = false
			}
		case 'f':
			if fileSeen {
				flush()
			}
			if !processSeen {
				valid = false
			}
			fileSeen = true
			file = value
			family, address, state = "", "", ""
		case 't':
			if !fileSeen {
				valid = false
			}
			family = value
		case 'n':
			if !fileSeen {
				valid = false
			}
			address = value
		case 'T':
			if !fileSeen {
				valid = false
			}
			if strings.HasPrefix(value, "ST=") {
				state = strings.TrimPrefix(value, "ST=")
			}
		default:
			valid = false
		}
	}
	flush()
	return out, valid
}
func parseAddress(value, family string) (string, int, bool) {
	i := strings.LastIndex(value, ":")
	if i < 0 {
		return "", 0, false
	}
	port, err := strconv.Atoi(value[i+1:])
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	addr := strings.Trim(value[:i], "[]")
	if addr == "*" {
		if family == "IPv4" {
			addr = "0.0.0.0"
		} else if family == "IPv6" {
			addr = "::"
		} else {
			return "", 0, false
		}
	}
	literal := addr
	if zone := strings.LastIndex(literal, "%"); zone >= 0 {
		literal = literal[:zone]
	}
	ip := net.ParseIP(literal)
	if ip == nil {
		return "", 0, false
	}
	if family == "IPv4" && (!strings.Contains(addr, ".") || strings.Contains(addr, ":")) {
		return "", 0, false
	}
	if family == "IPv6" && !strings.Contains(addr, ":") {
		return "", 0, false
	}
	return addr, port, true
}
func parseCWD(data []byte) (map[int]string, bool) {
	out := map[int]string{}
	seen := map[int]bool{}
	valid := true
	pid := 0
	cwdFile := false
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		switch line[0] {
		case 'p':
			p, err := strconv.Atoi(string(line[1:]))
			pid = p
			cwdFile = false
			if err != nil || p < 1 {
				valid = false
			}
		case 'f':
			cwdFile = pid > 0 && string(line[1:]) == "cwd"
			if !cwdFile {
				valid = false
			}
		case 'n':
			value := string(line[1:])
			if pid < 1 || !cwdFile || !strings.HasPrefix(value, "/") {
				valid = false
				continue
			}
			if seen[pid] {
				valid = false
				delete(out, pid)
				continue
			}
			seen[pid] = true
			out[pid] = value
		default:
			valid = false
		}
	}
	return out, valid
}
