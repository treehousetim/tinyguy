package printers

// The part of IPP (RFC 8010) the AirPrint bridge needs: reading and writing a message's
// header and attributes. A document after the attributes stays in the reader.

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
)

const (
	ippPrintJob        = 0x0002
	ippValidateJob     = 0x0004
	ippCreateJob       = 0x0005
	ippSendDocument    = 0x0006
	ippCancelJob       = 0x0008
	ippGetJobAttrs     = 0x0009
	ippGetJobs         = 0x000a
	ippGetPrinterAttrs = 0x000b
	ippCloseJob        = 0x003b

	ippBadRequest  = 0x0400
	ippNotPossible = 0x0404
	ippNotFound    = 0x0406
	ippBadFormat   = 0x040a
	ippInternal    = 0x0500
	ippBadOp       = 0x0501
	ippUnavailable = 0x0502

	groupOperation = 0x01
	groupJob       = 0x02
	groupEnd       = 0x03

	tagInteger  = 0x21
	tagBoolean  = 0x22
	tagEnum     = 0x23
	tagName     = 0x42
	tagKeyword  = 0x44
	tagURI      = 0x45
	tagCharset  = 0x47
	tagLanguage = 0x48
	tagMIME     = 0x49
)

// ippMaxAttrs is the most bytes of attributes a message may have.
const ippMaxAttrs = 1 << 20

var errIPP = errors.New("not a well-formed IPP message")

type ippValue struct {
	Tag  byte
	Data []byte
}

// ippAttr is an attribute with its values. A collection's members are further values, as
// they are in the message.
type ippAttr struct {
	Name   string
	Values []ippValue
}

type ippGroup struct {
	Tag   byte
	Attrs []ippAttr
}

// ippMessage is a request (Code is the operation) or an answer (Code is the status).
type ippMessage struct {
	Version uint16
	Code    uint16
	ID      uint32
	Groups  []ippGroup
}

func readIPP(r *bufio.Reader) (*ippMessage, error) {
	left := ippMaxAttrs
	take := func(n int) ([]byte, error) {
		if left -= n; left < 0 {
			return nil, errIPP
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, errIPP
		}
		return b, nil
	}
	head, err := take(8)
	if err != nil {
		return nil, err
	}
	m := &ippMessage{Version: binary.BigEndian.Uint16(head), Code: binary.BigEndian.Uint16(head[2:]), ID: binary.BigEndian.Uint32(head[4:])}
	field := func() ([]byte, error) {
		n, err := take(2)
		if err != nil {
			return nil, err
		}
		return take(int(binary.BigEndian.Uint16(n)))
	}
	for {
		t, err := take(1)
		if err != nil {
			return nil, err
		}
		tag := t[0]
		if tag == groupEnd {
			return m, nil
		}
		if tag < 0x10 {
			m.Groups = append(m.Groups, ippGroup{Tag: tag})
			continue
		}
		name, err := field()
		if err != nil {
			return nil, err
		}
		data, err := field()
		if err != nil {
			return nil, err
		}
		if len(m.Groups) == 0 {
			return nil, errIPP
		}
		g := &m.Groups[len(m.Groups)-1]
		if len(name) > 0 {
			g.Attrs = append(g.Attrs, ippAttr{Name: string(name)})
		} else if len(g.Attrs) == 0 {
			return nil, errIPP
		}
		a := &g.Attrs[len(g.Attrs)-1]
		a.Values = append(a.Values, ippValue{tag, data})
	}
}

func (m *ippMessage) bytes() []byte {
	b := binary.BigEndian.AppendUint16(nil, m.Version)
	b = binary.BigEndian.AppendUint16(b, m.Code)
	b = binary.BigEndian.AppendUint32(b, m.ID)
	for _, g := range m.Groups {
		b = append(b, g.Tag)
		for _, a := range g.Attrs {
			for i, v := range a.Values {
				name := a.Name
				if i > 0 {
					name = ""
				}
				b = append(b, v.Tag)
				b = binary.BigEndian.AppendUint16(b, uint16(len(name)))
				b = append(b, name...)
				b = binary.BigEndian.AppendUint16(b, uint16(len(v.Data)))
				b = append(b, v.Data...)
			}
		}
	}
	return append(b, groupEnd)
}

// find is the first attribute of that name in any group, or nil.
func (m *ippMessage) find(name string) *ippAttr {
	for g := range m.Groups {
		for a := range m.Groups[g].Attrs {
			if m.Groups[g].Attrs[a].Name == name {
				return &m.Groups[g].Attrs[a]
			}
		}
	}
	return nil
}

// text is the attribute's first value as text, or "".
func (m *ippMessage) text(name string) string {
	if a := m.find(name); a != nil {
		return a.Values[0].text()
	}
	return ""
}

// texts is every value of the attribute as text.
func (m *ippMessage) texts(name string) []string {
	var out []string
	if a := m.find(name); a != nil {
		for _, v := range a.Values {
			out = append(out, v.text())
		}
	}
	return out
}

func (m *ippMessage) yes(name string) bool {
	a := m.find(name)
	return a != nil && a.Values[0].Tag == tagBoolean && len(a.Values[0].Data) == 1 && a.Values[0].Data[0] == 1
}

// text is the value's text: textWithLanguage and nameWithLanguage without the language.
func (v ippValue) text() string {
	if v.Tag == 0x35 || v.Tag == 0x36 {
		d := v.Data
		if len(d) < 2 {
			return ""
		}
		n := 2 + int(binary.BigEndian.Uint16(d))
		if len(d) < n+2 {
			return ""
		}
		return string(d[n+2:])
	}
	return string(v.Data)
}

func ippText(tag byte, name string, values ...string) ippAttr {
	a := ippAttr{Name: name}
	for _, v := range values {
		a.Values = append(a.Values, ippValue{tag, []byte(v)})
	}
	return a
}

func ippInt(tag byte, name string, n uint32) ippAttr {
	return ippAttr{Name: name, Values: []ippValue{{tag, binary.BigEndian.AppendUint32(nil, n)}}}
}

// ippNew is a message with the two attributes every message starts with.
func ippNew(version, code uint16, id uint32, attrs ...ippAttr) *ippMessage {
	return &ippMessage{Version: version, Code: code, ID: id, Groups: []ippGroup{{Tag: groupOperation, Attrs: append([]ippAttr{
		ippText(tagCharset, "attributes-charset", "utf-8"),
		ippText(tagLanguage, "attributes-natural-language", "en")}, attrs...)}}}
}
