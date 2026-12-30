package importing

import (
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
)

const quotedPrintable = "QUOTED-PRINTABLE"

// modernizeCard rewrites the vCard 2.1 notation the codec cannot read: quoted-printable text, legacy charsets, and parameters without a name ("TEL;CELL:…").
// Properties that use none of these keep their content unchanged.
// Text that cannot be decoded is an error, so a contact is never stored garbled.
func modernizeCard(block string) (string, error) {
	properties := joinContinuations(strings.Split(block, "\r\n"))
	for i, property := range properties {
		modern, err := modernizeProperty(property)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(modern, " ") || strings.HasPrefix(modern, "\t") {
			// Only text folded onto a blank line starts like this; keep that blank line, or the text would fold onto the previous property.
			modern = "\r\n " + modern
		}
		properties[i] = modern
	}
	return strings.Join(properties, "\r\n"), nil
}

// joinContinuations returns one line per property, undoing folding (a leading space or tab) and quoted-printable soft line breaks (a trailing "=").
// It works on bytes before any decoding, because either kind of break may fall inside a multi-byte character.
// The last line is the card's END, which a dangling soft break must not swallow.
func joinContinuations(lines []string) []string {
	var properties []string
	var property strings.Builder
	property.WriteString(lines[0])
	isQuoted, softBreak := false, false

	for i, line := range lines[1:] {
		isEnd := i == len(lines)-2
		isFolded := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		switch {
		case softBreak && !isEnd:
		case isFolded:
			line = line[1:]
		default:
			properties = append(properties, property.String())
			property.Reset()
			isQuoted = declaresQuotedPrintable(line)
		}

		softBreak = false
		if isQuoted {
			line, softBreak = strings.CutSuffix(strings.TrimRight(line, " \t"), "=")
		}
		property.WriteString(line)
	}
	return append(properties, property.String())
}

func modernizeProperty(property string) (string, error) {
	header, value, ok := cutUnquoted(property, ':')
	if !ok {
		return decodeText(property, "")
	}

	name, params, _ := cutUnquoted(header, ';')
	modern := []string{name}
	charset, isQuoted := "", false
	for more := params != ""; more; {
		var param string
		param, params, more = cutUnquoted(params, ';')
		key, paramValue, isNamed := strings.Cut(param, "=")
		if !isNamed && isToken(param) {
			key, paramValue = impliedParam(param), param
			param = key + "=" + paramValue
		}
		switch {
		case strings.EqualFold(key, "CHARSET"):
			charset = strings.Trim(paramValue, "\" ")
		case strings.EqualFold(key, "ENCODING") && strings.EqualFold(paramValue, quotedPrintable):
			isQuoted = true
		default:
			modern = append(modern, param)
		}
	}

	header, err := decodeText(strings.Join(modern, ";"), "")
	if err != nil {
		return "", err
	}
	if isQuoted {
		value = decodeQuotedPrintable(value)
	}
	if value, err = decodeText(value, charset); err != nil {
		return "", err
	}
	if isQuoted {
		value = lineBreakEscaper.Replace(value)
	}
	return header + ":" + value, nil
}

// lineBreakEscaper keeps decoded line breaks inside the value; written raw, they would start a new property.
var lineBreakEscaper = strings.NewReplacer("\r\n", "\\n", "\n", "\\n", "\r", "\\n")

func declaresQuotedPrintable(line string) bool {
	header, _, _ := cutUnquoted(line, ':')
	return strings.Contains(strings.ToUpper(header), quotedPrintable)
}

// impliedParam names a bare vCard 2.1 parameter: an encoding, or otherwise a type such as CELL or HOME.
func impliedParam(value string) string {
	switch strings.ToUpper(value) {
	case quotedPrintable, "BASE64", "7BIT", "8BIT":
		return "ENCODING"
	default:
		return "TYPE"
	}
}

func isToken(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool {
		return r != '-' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	}) < 0
}

// cutUnquoted cuts s around the first separator outside double quotes.
func cutUnquoted(s string, separator byte) (before, after string, found bool) {
	inQuotes := false
	for i := range len(s) {
		switch {
		case s[i] == '"':
			inQuotes = !inQuotes
		case s[i] == separator && !inQuotes:
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// decodeQuotedPrintable resolves =XX escapes.
// A "=" that starts no escape stays as it is: exporters forget to escape it in URLs, and that is no reason to lose the contact.
func decodeQuotedPrintable(s string) string {
	var decoded strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '=' && i+2 < len(s) {
			if octet, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				decoded.Write(octet)
				i += 2
				continue
			}
		}
		decoded.WriteByte(s[i])
	}
	return decoded.String()
}

// decodeText converts text to UTF-8 from its declared charset.
// Without a declaration, text that is not valid UTF-8 is read as Windows-1252, the superset of Latin-1 that older address books write.
func decodeText(text, charset string) (string, error) {
	if charset == "" {
		if utf8.ValidString(text) {
			return text, nil
		}
		return charmap.Windows1252.NewDecoder().String(text)
	}

	declared, err := htmlindex.Get(charset)
	if err != nil {
		return "", fmt.Errorf("importing: unsupported charset: %w", err)
	}
	decoded, err := declared.NewDecoder().String(text)
	if err != nil {
		return "", fmt.Errorf("importing: decode declared charset: %w", err)
	}
	const replacement = string(utf8.RuneError)
	if strings.Contains(decoded, replacement) && !strings.Contains(text, replacement) {
		return "", fmt.Errorf("importing: text does not match its declared charset")
	}
	return decoded, nil
}
