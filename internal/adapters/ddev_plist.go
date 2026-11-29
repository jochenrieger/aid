package adapters

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"io"
	"unicode/utf16"
)

// bundleIdentifier returns the CFBundleIdentifier value of an Info.plist in
// the binary or the XML format. It reads the top-level dictionary only and
// returns false for anything it does not recognise.
func bundleIdentifier(data []byte) (string, bool) {
	if bytes.HasPrefix(data, []byte("bplist00")) {
		return binaryPlistString(data, "CFBundleIdentifier")
	}
	return xmlPlistString(data, "CFBundleIdentifier")
}

// binaryPlistString looks up a string value in the top-level dictionary of a
// binary property list. Every offset and length is checked against the data.
func binaryPlistString(data []byte, key string) (string, bool) {
	const header, trailer = 8, 32
	if len(data) < header+trailer {
		return "", false
	}
	tail := data[len(data)-trailer:]
	offsetSize, refSize := uint64(tail[6]), uint64(tail[7])
	count := binary.BigEndian.Uint64(tail[8:16])
	top := binary.BigEndian.Uint64(tail[16:24])
	table := binary.BigEndian.Uint64(tail[24:32])
	limit := uint64(len(data) - trailer)
	if offsetSize < 1 || offsetSize > 8 || refSize < 1 || refSize > 8 || count == 0 || count > limit || top >= count || table < header || table > limit || count*offsetSize > limit-table {
		return "", false
	}
	number := func(raw []byte) uint64 {
		value := uint64(0)
		for _, b := range raw {
			value = value<<8 | uint64(b)
		}
		return value
	}
	// object returns the position of an object's marker byte.
	object := func(index uint64) (uint64, bool) {
		if index >= count {
			return 0, false
		}
		at := table + index*offsetSize
		position := number(data[at : at+offsetSize])
		return position, position >= header && position < table
	}
	// length reads an object's element count and the position after it.
	length := func(at uint64) (uint64, uint64, bool) {
		info := uint64(data[at] & 0x0f)
		next := at + 1
		if info != 0x0f {
			return info, next, true
		}
		if next >= table || data[next]>>4 != 0x1 {
			return 0, 0, false
		}
		width := uint64(1) << (data[next] & 0x0f)
		if width > 8 || next+1+width > table {
			return 0, 0, false
		}
		value := number(data[next+1 : next+1+width])
		return value, next + 1 + width, value <= limit
	}
	text := func(index uint64) (string, bool) {
		at, ok := object(index)
		if !ok {
			return "", false
		}
		kind := data[at] >> 4
		n, next, ok := length(at)
		if !ok {
			return "", false
		}
		switch kind {
		case 0x5: // ASCII
			if n > table-next {
				return "", false
			}
			return string(data[next : next+n]), true
		case 0x6: // UTF-16, big endian
			if n > (table-next)/2 {
				return "", false
			}
			units := make([]uint16, n)
			for i := range units {
				units[i] = binary.BigEndian.Uint16(data[next+2*uint64(i):])
			}
			return string(utf16.Decode(units)), true
		}
		return "", false
	}
	// named compares an object with the key without decoding it, so that many
	// entries pointing at one long string cost no more than their count.
	named := func(index uint64) bool {
		at, ok := object(index)
		if !ok {
			return false
		}
		n, next, ok := length(at)
		if !ok || n != uint64(len(key)) {
			return false
		}
		switch data[at] >> 4 {
		case 0x5:
			return n <= table-next && string(data[next:next+n]) == key
		case 0x6:
			if n > (table-next)/2 {
				return false
			}
			for i := uint64(0); i < n; i++ {
				if binary.BigEndian.Uint16(data[next+2*i:]) != uint16(key[i]) {
					return false
				}
			}
			return true
		}
		return false
	}
	at, ok := object(top)
	if !ok || data[at]>>4 != 0xd {
		return "", false
	}
	n, next, ok := length(at)
	if !ok || n > (table-next)/(2*refSize) {
		return "", false
	}
	found, result := false, ""
	for i := uint64(0); i < n; i++ {
		if !named(number(data[next+i*refSize : next+(i+1)*refSize])) {
			continue
		}
		// A key that occurs twice is ambiguous.
		if found {
			return "", false
		}
		value := next + (n+i)*refSize
		if result, found = text(number(data[value : value+refSize])); !found {
			return "", false
		}
	}
	return result, found
}

// xmlPlistString looks up a string value in the top-level dictionary of an XML
// property list. The document must be complete and well formed: a plist root
// with one dict of alternating key and value elements. A key that occurs
// twice, stray text and a truncated document are rejected.
func xmlPlistString(data []byte, key string) (string, bool) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	// next returns the next element token, skipping comments, declarations
	// and white space. Any other text is an error.
	next := func() (xml.Token, bool) {
		for {
			token, err := decoder.Token()
			if err != nil {
				return nil, false
			}
			switch t := token.(type) {
			case xml.StartElement, xml.EndElement:
				return token, true
			case xml.CharData:
				if len(bytes.TrimSpace(t)) != 0 {
					return nil, false
				}
			}
		}
	}
	// content returns the text of the element just opened; it holds no
	// element.
	content := func() (string, bool) {
		var text bytes.Buffer
		for {
			token, err := decoder.Token()
			if err != nil {
				return "", false
			}
			switch t := token.(type) {
			case xml.CharData:
				text.Write(t)
			case xml.EndElement:
				return text.String(), true
			case xml.StartElement:
				return "", false
			}
		}
	}
	open := func(name string) bool {
		token, ok := next()
		start, isStart := token.(xml.StartElement)
		return ok && isStart && start.Name.Local == name
	}
	if !open("plist") || !open("dict") {
		return "", false
	}
	found, result := false, ""
	for {
		token, ok := next()
		if !ok {
			return "", false
		}
		if _, closed := token.(xml.EndElement); closed {
			break
		}
		start, isStart := token.(xml.StartElement)
		if !isStart || start.Name.Local != "key" {
			return "", false
		}
		name, ok := content()
		if !ok {
			return "", false
		}
		token, ok = next()
		value, isStart := token.(xml.StartElement)
		if !ok || !isStart {
			return "", false
		}
		if name != key {
			if decoder.Skip() != nil {
				return "", false
			}
			continue
		}
		if found || value.Name.Local != "string" {
			return "", false
		}
		if result, found = content(); !found {
			return "", false
		}
	}
	// The plist element closes and nothing but white space follows.
	if token, ok := next(); !ok {
		return "", false
	} else if _, closed := token.(xml.EndElement); !closed {
		return "", false
	}
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return result, found
		}
		if err != nil {
			return "", false
		}
		switch t := token.(type) {
		case xml.StartElement, xml.EndElement:
			return "", false
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return "", false
			}
		}
	}
}
