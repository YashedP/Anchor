// Package logtext makes an error's text fit for a log line
// (docs/features/logging.md, "Errors in lines"). It imports nothing of the app,
// so every package can use it.
package logtext

import (
	"regexp"
	"strings"
	"unicode"
)

const (
	// maxRunes bounds the text on a line.
	maxRunes = 1000
	// maxInput bounds what is cleaned at all, in bytes.
	maxInput = 16 << 10

	redacted = "[redacted]"
)

// The parts of "name: value", name="value" and {"name":"value"}, also inside a
// quoted string, where each quote has a backslash.
const (
	separator = `\\*["']?[ \t]*[:=]{1,2}>?[ \t]*`
	// quoted is a value in quotes or brackets, to the end of the text when
	// they are never closed.
	quoted = `\\+"[^"]*"?|"(?:[^"\\]|\\.)*"?|'(?:[^'\\]|\\.)*'?|\[[^\]]*\]?`
	// bare is a value without quotes, after its scheme if it has one. It
	// ends at a space, before the punctuation of the text around it.
	bare = `(?:(?:bearer|basic|digest|token)[ \t]+)?[^\s"<>]*[^\s"<>',;:.(){}\[\]]`
)

var (
	// reUserinfo is the user info of a URL of any scheme.
	reUserinfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s"'<>/?#]*@`)
	// reQuery is the whole query string and fragment of a URL or path, up to
	// the space that ends it.
	reQuery = regexp.MustCompile(`(?i)((?:https?://|[a-z0-9._~%:-]*/)[^\s"'<>?#]*)[?#][^\s"'<>]*`)
	// reQuotedQuery is the query string of a quoted relative URL, which has
	// no slash to know it by.
	reQuotedQuery = regexp.MustCompile("([\"'`][A-Za-z0-9._~%:/@!$&*+,;=-]*)\\?[^\\s\"'`<>]+")
	// reSecret is a named secret. The short names count only as whole words,
	// so sort_key and sort-key pass; the others also at the end of a longer
	// one, such as client_secret and accessToken.
	reSecret = regexp.MustCompile(`(?is)((?:(?:^|[^a-z0-9_-])(?:key|session|sig)|token|api[_-]?key|secret|password|passwd|authorization|signature)` +
		separator + `)(?:` + quoted + `|` + bare + `)`)
	// reCookie is every pair of a cookie header.
	reCookie = regexp.MustCompile(`(?is)(cookie` + separator + `)(?:` + quoted + `|[^\s;"<>]+(?:;[ \t]*[^\s;"<>]+)*)`)
	// reCode is a code, which may be a sign-in code or a status.
	reCode = regexp.MustCompile(`(?is)((?:^|[^a-z0-9_-])code` + separator + `)(` + quoted + `|[^\s"'<>,;&(){}\[\]]+)`)
	// reStatus is a code that is no secret: an HTTP or exit status, or the
	// shape of a SQLSTATE.
	reStatus = regexp.MustCompile(`^(?:[0-9]{1,4}|[0-9A-Z]{5})$`)
	// reEmail is an e-mail address, also percent-encoded, once or twice.
	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+(?:@|%(?:25)?40)[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
)

// The general forms, cut after the ones above.
var (
	reAuthScheme  = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9._~+/=-]{4,}`)
	reSecretParam = regexp.MustCompile(`(?i)\b(token|access_token|refresh_token|id_token|api_key|apikey|secret|password|passwd|session|session_id|csrf|signature|sig|auth|key)\s*=\s*[^\s&;,"'<>]+`)
)

// Error is err as a log line may show it: on one line, bounded, with the query
// string and user info of every URL, named secrets and e-mail addresses cut.
// Use it for an error that came from an outbound call or can quote a URL:
// net/http puts the whole URL in its errors.
func Error(err error) string {
	if err == nil {
		return ""
	}

	return Text(err.Error())
}

// Clean is Error for a line at error level. It stays an error value, because
// the Sentry handler makes an exception only of those. It does not unwrap: the
// chain below holds the raw text.
func Clean(err error) error {
	if err == nil {
		return nil
	}

	return cleaned(Text(err.Error()))
}

type cleaned string

func (c cleaned) Error() string { return string(c) }

// Text is Error for text that is no longer an error.
func Text(text string) string {
	text = bound(text)
	text = reUserinfo.ReplaceAllString(text, "$1")
	text = reQuery.ReplaceAllString(text, "$1")
	text = reQuotedQuery.ReplaceAllString(text, "$1")
	text = reCookie.ReplaceAllString(text, "$1"+redacted)
	text = reSecret.ReplaceAllString(text, "$1"+redacted)
	text = reCode.ReplaceAllStringFunc(text, cutCode)
	text = reEmail.ReplaceAllString(text, "[email]")

	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, text)

	text = reAuthScheme.ReplaceAllString(text, "$1 "+redacted)
	text = reSecretParam.ReplaceAllString(text, "$1="+redacted)
	text = strings.Join(strings.Fields(text), " ")

	if runes := []rune(text); len(runes) > maxRunes {
		text = string(runes[:maxRunes-3]) + "..."
	}

	return text
}

// bound keeps the start of an overlong text, up to a space: half a
// secret would not be recognised.
func bound(text string) string {
	if len(text) <= maxInput {
		return text
	}

	end := strings.LastIndexAny(text[:maxInput], " \t\r\n")
	if end < 0 {
		return "[one word too long to log]"
	}

	return text[:end]
}

// cutCode cuts the value of one reCode match unless it is a status.
// Every SQLSTATE holds a digit.
func cutCode(match string) string {
	parts := reCode.FindStringSubmatch(match)
	if len(parts) != 3 { //nolint:mnd // The match, the name and the value.
		return redacted
	}

	value := strings.Trim(parts[2], `\"'.:`)
	if reStatus.MatchString(value) && strings.ContainsAny(value, "0123456789") {
		return match
	}

	return parts[1] + redacted
}
