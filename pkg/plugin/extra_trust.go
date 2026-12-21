// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package plugin

import (
	"os"
)

// ruTrustBundle is the Mozilla bundle plus the Russian Trusted Root and Sub
// CA, built by github-actions.Dockerfile. It is NOT the system store and not
// under /etc/ssl/certs: a stack that never talks to a Russian endpoint must not
// trust that CA while it holds cloud credentials.
var ruTrustBundle = "/usr/local/share/sc/ca/ca-certificates-ru.crt"

// pluginsNeedingRUTrust lists plugins whose cloud APIs can present certificates
// issued by the Russian Trusted Root CA.
var pluginsNeedingRUTrust = map[string]bool{
	"yandex": true,
}

// ensureExtraTrust points SSL_CERT_FILE at the RU bundle before a plugin that
// needs it is spawned. It is set process-wide on purpose: the yandex Pulumi
// provider is started by the shared Pulumi engine, not by the plugin, so a
// plugin-only environment would not reach it. The scope is therefore the whole
// run of a stack that loads the yandex plugin, and nothing else. An
// operator-set SSL_CERT_FILE always wins (it must then include the RU CAs for
// yandex endpoints that need them).
func ensureExtraTrust(pluginName string) bool {
	if !pluginsNeedingRUTrust[pluginName] || os.Getenv("SSL_CERT_FILE") != "" {
		return false
	}
	if fi, err := os.Stat(ruTrustBundle); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	return os.Setenv("SSL_CERT_FILE", ruTrustBundle) == nil
}
