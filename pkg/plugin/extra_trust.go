// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"os"
	"strings"
)

// ruTrustBundle is the Mozilla bundle plus the Russian Trusted Root and Sub
// CA, built by github-actions.Dockerfile. It is NOT the system store: a stack
// that never talks to a Russian endpoint must not trust that CA while it holds
// cloud credentials.
var ruTrustBundle = "/etc/ssl/certs/ca-certificates-ru.crt"

// pluginsNeedingRUTrust lists plugins whose cloud APIs can present certificates
// issued by the Russian Trusted Root CA.
var pluginsNeedingRUTrust = map[string]bool{
	"yandex": true,
}

// ensureExtraTrust points SSL_CERT_FILE at the RU bundle before a plugin that
// needs it is spawned. The plugin process and every Pulumi provider started
// after this inherit the variable; SC core's own TLS pool is already loaded and
// keeps the system store. An operator-set SSL_CERT_FILE always wins, and
// SC_TRUST_RU_CA=true opts in any stack.
func ensureExtraTrust(pluginName string) bool {
	if os.Getenv("SSL_CERT_FILE") != "" {
		return false
	}
	optIn := strings.EqualFold(os.Getenv("SC_TRUST_RU_CA"), "true")
	if !optIn && !pluginsNeedingRUTrust[pluginName] {
		return false
	}
	if _, err := os.Stat(ruTrustBundle); err != nil {
		return false
	}
	return os.Setenv("SSL_CERT_FILE", ruTrustBundle) == nil
}
