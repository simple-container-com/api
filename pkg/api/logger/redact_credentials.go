// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package logger

import (
	"regexp"
	"strings"
)

// A credential reaches a log in more shapes than the `name: value` pair the
// field rules in redact.go recognise, and those rules stop at the first value
// they find. The renderings below are the ones that got past them: an object
// printed by a language SDK, which quotes with `'`; both sides of a preview
// diff, where the rule replaced the old value and left the new one; a
// connection string carrying the password in its authority; a container's
// environment as a name/value list, where nothing in the key says what the
// value is; an Authorization header, whose name says nothing either; and a
// secret key with no name beside it at all.
var (
	// A credential field and the quote that opens its value: JSON (escaped any
	// number of times), YAML, a Pulumi diff with its colour tags, and an object
	// printed by Node.js. The quote is the only capture, so both alternatives
	// hand the scanner the same group.
	credentialOpener = regexp.MustCompile(`(?:` + credentialKeyed + `|` + credentialNamed + `)(\\*["'])`)
	// The value on the right of a diff: "old" => "new". Anchored, because it is
	// only looked for where the value on the left ended.
	diffNewValue = regexp.MustCompile(`^` + gap + `=>` + gap + `(\\*["'])`)
	// An Authorization header. Its name carries no credential word, so the
	// scheme that follows is what identifies the value.
	authorizationHeader = regexp.MustCompile(`(?i)((?:proxy-)?authorization(?:\\*")?` + gap + `[:=]` + gap + `(?:\\*")?(?:bearer|basic|token)[ \t]+)` + credentialValue)
	// `NAME=value` in a query string, where `&` begins the next parameter. The
	// separator in front of the name is what says the value is in a query
	// string; this runs first, so the rule below never sees one.
	queryCredential = regexp.MustCompile(`(?i)([?&]` + credentialWord + `=)` + queryValue)
	// `NAME=value` anywhere else, with no token boundary in front of it, so a
	// credential on a command line or in an environment is caught too. Here `&`
	// is an ordinary character: a generated password may contain one, and
	// stopping at it left the rest of the password in the log. A `?` or `&` in
	// front of the name is what the rule above owns, and is excluded here: a
	// redacted value cannot match twice, but a value that rule *keeps* can, and
	// this one would read the `&` after it as part of the value.
	assignedCredential = regexp.MustCompile(`(?i)((?:^|[^?&])` + credentialWord + `=)` + assignedValue)
	// A Telegram bot token, in the URL it is used in and on its own. The bot id
	// before the colon is kept: it names the bot, not the secret. The host is
	// deliberately not part of the pattern — it is public — and the `bot` prefix
	// is what catches the token where `bot` sits against the id, so the bare
	// token rule's word boundary cannot.
	telegramBotURL   = regexp.MustCompile(`(\bbot[0-9]{5,16}:)[A-Za-z0-9_-]{20,}`)
	telegramBotToken = regexp.MustCompile(`\b([0-9]{8,16}:)[A-Za-z0-9_-]{30,}\b`)
	// The password in a connection string: scheme://user:password@host. A port
	// and a path are not passwords, so neither `/` nor a further `:` may appear.
	urlPassword = regexp.MustCompile(`(://[^\s/:@"'\\]*:)[^\s/@"'\\]+@`)
	// A run that can hold a bare AWS secret access key, with the escape in front
	// of it whose letter would otherwise count as part of the run.
	secretKeyRun = regexp.MustCompile(`(\\[nrt])?[A-Za-z0-9/+]{40,}`)
	// A value that is nothing but a `${...}` reference. Anchored at both ends:
	// every value class reads a reference together with whatever surrounds it,
	// so a value that merely contains one is told apart from one that is only a
	// reference.
	singleReference = regexp.MustCompile(`^` + reference + `$`)
)

const (
	// credentialKeyed is a credential field name and the separator after it.
	credentialKeyed = credentialWord + `(?:\\*["'])?` + gap + `[:=]` + gap
	// credentialNamed is the name/value pair a container's environment is
	// rendered as, in a task definition or in a diff of one:
	// `{"name":"DB_PASSWORD","value":"..."}`. The credential is named by the
	// neighbouring field, so a rule that reads the key sees nothing.
	credentialNamed = `(?i:name)(?:\\*["'])?` + gap + `[:=]` + gap + `(?:\\*["'])?[\w.-]*` + credentialWord +
		`[\w.-]*(?:\\*["'])?` + nameValueGap + `(?:\\*["'])?(?i:value)(?:\\*["'])?` + gap + `[:=]` + gap
	// nameValueGap separates the `name` field from the `value` field that names
	// it. Pretty-printed JSON puts the two on separate lines, and a diff of a
	// container's environment drops the comma as well, so both are optional, as
	// is the marker a diff puts at the head of the second line. At most one line
	// break, so the two fields have to be neighbours.
	nameValueGap = gap + `,?` + gap + `(?:\r?\n` + gap + `[~+-]?` + gap + `)?`
	// queryValue is a value in a query string, which ends at the `&` before the
	// next parameter. assignedValue is the same without that terminator. Both
	// read their tail as a sequence of references and plain runs, for the reason
	// valueTail gives, and both exclude a leading `[`, so an already-replaced
	// value reads as no value.
	queryValue    = `(?:` + reference + `|[^\s"'\\&,;=)}\]$\[-])` + queryTail
	assignedValue = `(?:` + reference + `|[^\s"'\\,;=)}\]$\[-])` + assignedTail
	queryTail     = `(?:` + reference + `|\$|[^\s"'\\&,;)}\]$]+)*`
	assignedTail  = `(?:` + reference + `|\$|[^\s"'\\,;)}\]$]+)*`
	// gap is what a renderer puts between a name and its value besides
	// whitespace: an ANSI colour escape, or the colour tag Pulumi's own
	// renderer emits.
	gap = `(?:[ \t]|\x1b\[[0-9;]*m|<\{%[^%]*%\}>)*`
	// awsSecretKeyLen is the length of an AWS secret access key.
	awsSecretKeyLen = 40
)

// redactCredentials replaces the credential values the field rules in redact.go
// do not reach. It is idempotent, like everything Redact does: a value it has
// already replaced reads as a placeholder it keeps, or as no value at all.
func redactCredentials(s string) string {
	s = redactQuoted(s)
	s = redactFieldValue(authorizationHeader, s)
	s = redactFieldValue(queryCredential, s)
	s = redactFieldValue(assignedCredential, s)
	s = telegramBotURL.ReplaceAllString(s, "${1}"+redacted)
	s = telegramBotToken.ReplaceAllString(s, "${1}"+redacted)
	s = urlPassword.ReplaceAllString(s, "${1}"+redacted+"@")
	return secretKeyRun.ReplaceAllStringFunc(s, func(run string) string {
		escape := ""
		if run[0] == '\\' {
			escape, run = run[:2], run[2:]
		}
		if looksLikeAWSSecretKey(run) {
			return escape + redacted
		}
		return escape + run
	})
}

// redactQuoted replaces the quoted value of every credential field, and the
// value after it when the field is rendered as a diff.
func redactQuoted(s string) string {
	var out strings.Builder
	for {
		m := credentialOpener.FindStringSubmatchIndex(s)
		if m == nil {
			out.WriteString(s)
			return out.String()
		}
		for m != nil {
			quote := s[m[2]:m[3]]
			out.WriteString(s[:m[3]])
			s = s[m[3]:]
			end := closingQuote(s, quote)
			if keepValue(s[:end]) {
				out.WriteString(s[:end])
			} else {
				out.WriteString(redacted)
			}
			s = s[end:]
			if !strings.HasPrefix(s, quote) {
				break
			}
			// The value was closed, so a `=> "new"` after it is the other side
			// of a diff of the same field and holds the same kind of secret.
			out.WriteString(quote)
			s = s[len(quote):]
			m = diffNewValue.FindStringSubmatchIndex(s)
		}
	}
}

// closingQuote returns where the value opened by quote ends: at the next quote
// escaped no more than the opening one, or at the end of the line when the
// value is cut off, as a truncated message leaves it.
func closingQuote(s, quote string) int {
	escapes, mark := len(quote)-1, quote[len(quote)-1]
	backslashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			backslashes++
			continue
		case '\n':
			return i
		case mark:
			if backslashes <= escapes {
				return i - backslashes
			}
			// `"C:\\"` ends with an escaped backslash, not an escaped quote.
			if escapes == 0 && backslashes%2 == 0 {
				return i
			}
		}
		backslashes = 0
	}
	return len(s)
}

// redactFieldValue replaces the value a rule matched after its first capture
// group, unless that value is one worth keeping.
func redactFieldValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		prefix := re.FindStringSubmatch(match)[1]
		if keepValue(strings.Trim(match[len(prefix):], `"'`)) {
			return match
		}
		return prefix + redacted
	})
}

// keepValue reports whether a value is a reference or a placeholder rather than
// a secret: `${secret:name}`, `[secret]`, `[unknown]`. They are what makes a
// diff of a credential readable, and none of them is the credential. The whole
// value has to be the reference: `${x}realsecret` begins with one and ends with
// a secret, and keeping it whole printed the secret.
func keepValue(v string) bool {
	return v == "" || v == "[secret]" || v == "[unknown]" || v == redacted ||
		singleReference.MatchString(v)
}

// looksLikeAWSSecretKey tells 40 random base64 characters from the other runs of
// that length a log carries: a commit SHA and an image digest are hex, and a
// name or a path is mostly lower case.
func looksLikeAWSSecretKey(run string) bool {
	if len(run) != awsSecretKeyLen {
		return false
	}
	var upper, lower, digits int
	for _, c := range run {
		switch {
		case c >= 'A' && c <= 'Z':
			upper++
		case c >= 'a' && c <= 'z':
			lower++
		case c >= '0' && c <= '9':
			digits++
		}
	}
	return upper >= 7 && lower >= 7 && lower <= 26 && digits >= 1
}
