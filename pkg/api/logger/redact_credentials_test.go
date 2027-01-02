// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package logger

import (
	"encoding/json"
	"strings"
	"testing"
)

// A secret scanner reads the source of a test as readily as the source of a
// program, and the example credentials published by AWS are among the shapes it
// knows. Every value below is therefore built here rather than written down, so
// there is nothing in this file for a scanner to find.
func fakeSecret(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[(i*7+3)%len(alphabet)]
	}
	return string(b)
}

// fakeValue builds a short deterministic value for the places a password or a
// token is needed. Its only purpose is to not spell a credential-shaped literal.
func fakeValue(seed string) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, 12)
	for i := range b {
		b[i] = alphabet[(i*5+int(seed[0]))%len(alphabet)]
	}
	return string(b)
}

// fakeAWSKeyID and fakeAWSSecretKey have the shape of an AWS key pair: an id
// that is recognisable on its own, and a secret key that is only recognisable
// by its length and its mix of characters.
func fakeAWSKeyID() string     { return "AKIA" + strings.ToUpper(fakeSecret(16)) }
func fakeAWSSecretKey() string { return fakeSecret(awsSecretKeyLen) }

// connectionURL assembles a connection string from its parts, so a
// `scheme://user:password@host` URL never appears in the source — a secret
// scanner matches that shape and reports it however fake the password is.
func connectionURL(scheme, user, password, host string) string {
	return scheme + "://" + user + ":" + password + "@" + host
}

// ampersandPassword is a generated password with an `&` in the middle of it,
// which is the character the query-string rule treats as a terminator.
func ampersandPassword() string {
	v := fakeValue("amp")
	return v[:6] + "&" + v[6:]
}

// referenceWithTail is a value that begins as a `${...}` reference and ends as
// a credential. Unquoted, it is the form that reached a log whole: the value
// class stopped at the closing brace, which made the truncated reference in
// front read as the whole value, and the secret behind it was never looked at.
func referenceWithTail(seed string) string {
	return "${prefix}" + fakeValue(seed)
}

// dollarPassword is a generated password with a `$` in the middle of it that
// opens no reference. A value is read as references and plain runs, and a run
// gives up at a `$` so the reference after one can be taken whole, so this is
// what pins that such a password is still read to its end.
func dollarPassword() string {
	v := fakeValue("dlr")
	return v[:6] + "$" + v[6:]
}

// The renderings the key-name rules do not reach. Each case is also redacted a
// second time: the logger redacts every line it prints, and some callers redact
// their own input first, so a replacement must survive being made twice.
func TestRedactRemovesMoreCredentialFormats(t *testing.T) {
	secret, token := fakeAWSSecretKey(), fakeSecret(32)
	botToken := "1234567890:" + fakeSecret(35)
	pw := fakeValue("pwd")
	mongoURL := connectionURL("mongodb+srv", "app", pw, "db.example.com/app?retryWrites=true")
	mongoWant := connectionURL("mongodb+srv", "app", "[redacted]", "db.example.com/app?retryWrites=true")
	pgURL := connectionURL("postgres", "deployer", pw, "db:5432/app")
	pgWant := connectionURL("postgres", "deployer", "[redacted]", "db:5432/app")

	for name, tc := range map[string]struct{ text, want string }{
		"Node.js object": {
			`{ region: 'eu-central-1', secretKey: '` + secret + `', token: '` + fakeValue("tok") + `' }`,
			`{ region: 'eu-central-1', secretKey: '[redacted]', token: '[redacted]' }`,
		},
		"both sides of a diff": {
			"      ~ secretKey: \"" + secret + "\" => \"" + fakeSecret(40) + "\"\n      ~ region   : \"eu\" => \"us\"\n",
			"      ~ secretKey: \"[redacted]\" => \"[redacted]\"\n      ~ region   : \"eu\" => \"us\"\n",
		},
		"a diff with colour tags": {
			`~ password<{%reset%}>: <{%fg 1%}>"` + pw + `"<{%reset%}> => <{%fg 2%}>"` + fakeValue("new") + `"`,
			`~ password<{%reset%}>: <{%fg 1%}>"[redacted]"<{%reset%}> => <{%fg 2%}>"[redacted]"`,
		},
		"a diff of a reference": {
			`~ password: "[secret]" => "` + pw + `"`,
			`~ password: "[secret]" => "[redacted]"`,
		},
		"a name/value list": {
			`{"name":"DB_PASSWORD","value":"` + pw + `"},{"name":"STAGE","value":"prod"}`,
			`{"name":"DB_PASSWORD","value":"[redacted]"},{"name":"STAGE","value":"prod"}`,
		},
		"a name/value list printed by Node.js": {
			`[ { name: 'API_KEY', value: '` + fakeValue("apk") + `' }, { name: 'STAGE', value: 'prod' } ]`,
			`[ { name: 'API_KEY', value: '[redacted]' }, { name: 'STAGE', value: 'prod' } ]`,
		},
		"an Authorization header": {
			"Authorization: Bearer " + token + "\nAccept: application/json",
			"Authorization: Bearer [redacted]\nAccept: application/json",
		},
		"an Authorization header in JSON": {
			`{"Authorization":"Bearer ` + token + `","Accept":"application/json"}`,
			`{"Authorization":"Bearer [redacted]","Accept":"application/json"}`,
		},
		"a Telegram API URL": {
			"POST https://api.telegram.org/bot" + botToken + "/sendMessage failed",
			"POST https://api.telegram.org/bot1234567890:[redacted]/sendMessage failed",
		},
		"a bare Telegram bot token": {
			"chat " + botToken + " unreachable",
			"chat 1234567890:[redacted] unreachable",
		},
		"a password in a connection string": {
			"uri: " + mongoURL,
			"uri: " + mongoWant,
		},
		"a password in a Postgres URL": {
			pgURL,
			pgWant,
		},
		"a bare secret key": {
			"resp: " + secret + ", region: eu-central-1",
			"resp: [redacted], region: eu-central-1",
		},
		"a bare secret key after an escape": {
			`resp:\n` + secret + `\nregion: eu`,
			`resp:\n[redacted]\nregion: eu`,
		},
		"a credential in a query string": {
			"GET /hook?chat_id=1&api_key=" + fakeValue("qry") + "&dry_run=true",
			"GET /hook?chat_id=1&api_key=[redacted]&dry_run=true",
		},
		// Outside a query string `&` belongs to the value. Stopping at it left
		// the rest of the password in the log.
		"a password containing an ampersand": {
			"env: DB_PASSWORD=" + ampersandPassword() + " AWS_REGION=eu-central-1",
			"env: DB_PASSWORD=[redacted] AWS_REGION=eu-central-1",
		},
		"a password containing an ampersand, quoted": {
			`{"password":"` + ampersandPassword() + `","user":"deployer"}`,
			`{"password":"[redacted]","user":"deployer"}`,
		},
		// A value that begins with a reference and ends with a secret is not a
		// reference.
		"a reference with a secret after it": {
			`password: "${prefix}` + fakeValue("ref") + `"`,
			`password: "[redacted]"`,
		},
		// Pretty-printed JSON puts the value on the line after the name.
		"a name/value list over two lines": {
			"{\n  \"name\": \"DB_PASSWORD\",\n  \"value\": \"" + fakeValue("pwd") + "\"\n}",
			"{\n  \"name\": \"DB_PASSWORD\",\n  \"value\": \"[redacted]\"\n}",
		},
		// A diff of a container's environment drops the comma as well.
		"a name/value diff over two lines": {
			"      ~ name : \"DB_PASSWORD\"\n        value: \"" + fakeValue("pwd") + "\"\n",
			"      ~ name : \"DB_PASSWORD\"\n        value: \"[redacted]\"\n",
		},
		// And marks the second line too.
		"a name/value diff marking both lines": {
			"      ~ name : \"DB_PASSWORD\"\n      ~ value: \"" + fakeValue("pwd") + "\"\n",
			"      ~ name : \"DB_PASSWORD\"\n      ~ value: \"[redacted]\"\n",
		},
		"a value holding an escaped quote": {
			`{"password":"a\"b","user":"deployer"}`,
			`{"password":"[redacted]","user":"deployer"}`,
		},
		"a value cut off by a truncated message": {
			"password: \"" + fakeValue("cut") + "\nnext line",
			"password: \"[redacted]\nnext line",
		},
		"a reference is not a secret": {
			`password: "${secret:db-password}"`,
			`password: "${secret:db-password}"`,
		},
		"an unquoted reference is not a secret": {
			`~ password: ${secret:db-password} => ${secret:db-password-2}`,
			`~ password: ${secret:db-password} => ${secret:db-password-2}`,
		},
		"an assigned reference is not a secret": {
			`DB_PASSWORD=${secret:db-password}`,
			`DB_PASSWORD=${secret:db-password}`,
		},
		"a reference in a query string is not a secret": {
			`GET /hook?api_key=${secret:api-key}&dry_run=true`,
			`GET /hook?api_key=${secret:api-key}&dry_run=true`,
		},
		// A value that begins as a reference and ends as a secret, in each of the
		// renderings that carry one unquoted. The quoted rendering is the case
		// above it; these are the ones the closing brace hid.
		"an unquoted reference with a secret after it": {
			`password: ` + referenceWithTail("uq1"),
			`password: [redacted]`,
		},
		"an unquoted reference with a secret after it, against the colon": {
			`password:` + referenceWithTail("uq2"),
			`password:[redacted]`,
		},
		"an assigned reference with a secret after it": {
			`DB_PASSWORD=` + referenceWithTail("uq3"),
			`DB_PASSWORD=[redacted]`,
		},
		"a reference with a secret after it in a query string": {
			`GET /hook?api_key=` + referenceWithTail("uq4") + `&dry_run=true`,
			`GET /hook?api_key=[redacted]&dry_run=true`,
		},
		// Where the tail ends. Each of these characters closes a value in some
		// rendering, and what follows it belongs to the log, not to the secret.
		"a tail ending at a comma keeps the next field": {
			`{token=` + referenceWithTail("tc") + `, region=eu-central-1}`,
			`{token=[redacted], region=eu-central-1}`,
		},
		"a tail ending at a semicolon": {
			`export PASSWORD=` + referenceWithTail("ts") + `; echo done`,
			`export PASSWORD=[redacted]; echo done`,
		},
		"a tail ending at a closing parenthesis": {
			`connect(password: ` + referenceWithTail("tp") + `)`,
			`connect(password: [redacted])`,
		},
		"a tail ending at a closing brace": {
			`{password: ` + referenceWithTail("tb") + `}`,
			`{password: [redacted]}`,
		},
		"a tail ending at a closing bracket": {
			`args: [password=` + referenceWithTail("tk") + `]`,
			`args: [password=[redacted]]`,
		},
		"a tail ending at an escape": {
			`password: ` + referenceWithTail("te") + `\nnext line`,
			`password: [redacted]\nnext line`,
		},
		// The same value with something in front of the reference, which is how a
		// prefixed token renders. The reference is a segment of the value rather
		// than its head, and reading the value as one run stopped at the closing
		// brace and handed back the secret behind it.
		"a reference in the middle of a field value": {
			`password: pre` + referenceWithTail("mf"),
			`password: [redacted]`,
		},
		"a reference in the middle of an assigned value": {
			`token=sk-` + referenceWithTail("ma"),
			`token=[redacted]`,
		},
		"a reference in the middle of a value in a query string": {
			`GET /hook?api_key=sk-` + referenceWithTail("mq") + `&dry_run=true`,
			`GET /hook?api_key=[redacted]&dry_run=true`,
		},
		"a reference in the middle of a value keeps the next field": {
			`{token=sk-` + referenceWithTail("mn") + `, region=eu-central-1}`,
			`{token=[redacted], region=eu-central-1}`,
		},
		// A `$` that opens no reference is an ordinary character of the value, and
		// a password is allowed to contain one.
		"a dollar that opens no reference does not end the value": {
			`password: ` + dollarPassword(),
			`password: [redacted]`,
		},
		// What cannot start a value. `[` keeps Redact idempotent, and `-` leaves
		// PEM armour to the key rules, which replace the block as a whole.
		"an already-redacted unquoted value is left alone": {
			`password: [redacted]`,
			`password: [redacted]`,
		},
		"a value starting with a dash is left to the key rules": {
			"private_key: -----BEGIN PRIVATE KEY-----\n" + fakeSecret(64) + "\n-----END PRIVATE KEY-----",
			"private_key: -----[redacted] PRIVATE KEY-----",
		},
		"a placeholder is not a secret": {
			`~ apiKey: "[secret]" => "[secret]"`,
			`~ apiKey: "[secret]" => "[secret]"`,
		},
	} {
		if got := Redact(tc.text); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
		if got := Redact(tc.want); got != tc.want {
			t.Errorf("%s: a second pass changed it:\n%s", name, got)
		}
	}
}

// A provider's configuration is traced as JSON embedded in a message, so the
// quotes around its values arrive escaped once per level of embedding.
func TestRedactRemovesCredentialsAtEveryEscapingDepth(t *testing.T) {
	keyID, secret := fakeAWSKeyID(), fakeAWSSecretKey()
	text := `{"region":"eu-central-1","accessKey":"` + keyID + `","secretAccessKey":"` + secret + `"}`
	for depth := 0; depth < 3; depth++ {
		got := Redact(text)
		if strings.Contains(got, keyID) || strings.Contains(got, secret) {
			t.Errorf("depth %d: a credential survived:\n%s", depth, got)
		}
		if !strings.Contains(got, "eu-central-1") {
			t.Errorf("depth %d: the rest of the configuration was lost:\n%s", depth, got)
		}
		escaped, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		text = string(escaped)
	}
}

// What must not be mistaken for a credential. A log is read to find out what
// happened, and a redaction in the wrong place costs exactly that.
func TestRedactLeavesCredentialLookalikesAlone(t *testing.T) {
	for _, text := range []string{
		"commit 0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c",
		"image app@sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"arn:aws:iam::aws:policy/service-role/AmazonEC2ContainerServiceforEC2Role",
		`tokenUrl: "https://example.com/oauth/token"`,
		"urn:pulumi:prod::app::random:index/randomPassword:RandomPassword::db-password",
		"https://example.com:8443/health",
		"git@github.com:simple-container-com/api.git",
		`{"name":"STAGE","value":"prod"}`,
		`+ password: "[secret]"`,
		"Resources: 3 to update, 12 unchanged",
	} {
		if got := Redact(text); got != text {
			t.Errorf("changed:\n%s\n->\n%s", text, got)
		}
	}
}

// Redacting the whole set at once, twice. The rules run one after another, so a
// line that holds several credentials is where one rule can leave a value in a
// shape the next one mangles.
func TestRedactIsIdempotentOverEveryFormat(t *testing.T) {
	keyID, secret, token := fakeAWSKeyID(), fakeAWSSecretKey(), fakeSecret(32)
	pw := fakeValue("pwd")
	lines := []string{
		`{"accessKey":"` + keyID + `","secretAccessKey":"` + secret + `","region":"eu-central-1"}`,
		`{ secretKey: '` + secret + `', region: 'eu-central-1' }`,
		`      ~ secretKey: "` + secret + `" => "` + fakeSecret(40) + `"`,
		`~ password<{%reset%}>: <{%fg 1%}>"` + pw + `"<{%reset%}> => <{%fg 2%}>"` + fakeValue("new") + `"`,
		`{"name":"DB_PASSWORD","value":"` + pw + `"}`,
		"Authorization: Bearer " + token,
		"https://api.telegram.org/bot1234567890:" + fakeSecret(35) + "/sendMessage",
		connectionURL("mongodb+srv", "app", pw, "db.example.com/app"),
		"AWS_SECRET_ACCESS_KEY=" + secret + " AWS_REGION=eu-central-1",
		"DB_PASSWORD=" + ampersandPassword() + " AWS_REGION=eu-central-1",
		"{\n  \"name\": \"DB_PASSWORD\",\n  \"value\": \"" + pw + "\"\n}",
		`password: "${prefix}` + pw + `"`,
		`password: ${prefix}` + pw,
		"DB_PASSWORD=${prefix}" + pw,
		`{token=${prefix}` + pw + `, region=eu-central-1}`,
		`password: pre${prefix}` + pw,
		"token=sk-${prefix}" + pw,
		`password: ` + dollarPassword(),
		`password: ${secret:db-password}`,
		"resp: " + keyID + "," + secret + ",eu-central-1",
		`password: "${secret:db-password}"`,
		"Resources: 3 to update, 12 unchanged",
	}
	combined := strings.Join(lines, "\n") + "\n"

	once := Redact(combined)
	for _, secret := range []string{keyID, secret, token, pw, fakeValue("new")} {
		if strings.Contains(once, secret) {
			t.Errorf("a credential survived:\n%s", once)
			break
		}
	}
	if !strings.Contains(once, "eu-central-1") || !strings.Contains(once, "Resources: 3 to update") {
		t.Errorf("the rest of the output was lost:\n%s", once)
	}
	if twice := Redact(once); twice != once {
		t.Errorf("redacting twice changed the output:\n%s\n->\n%s", once, twice)
	}
}
