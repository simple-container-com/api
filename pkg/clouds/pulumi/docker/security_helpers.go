// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package docker

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	sdk "github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/simple-container-com/api/pkg/api"
	"github.com/simple-container-com/api/pkg/security/provenance"
)

// --- Shell utilities ---

// shellQuote wraps value in POSIX single quotes, escaping embedded quotes.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// shellEscape escapes a string for use in a double-quoted shell string.
func shellEscape(s string) string {
	return strings.NewReplacer("`", "\\`", "$", "\\$", "\"", "\\\"", "\\", "\\\\").Replace(s)
}

// securityPATHPrefix ensures $HOME/.local/bin and /usr/local/bin are on PATH
// before running security tools. Go-side os.Setenv does not propagate to
// Pulumi local.Command subshells.
//
// It also gives every command a private copy of cosign's TUF cache. Pulumi
// runs sign, verify and attest for all images in parallel, and a shared cache
// fails under that with "tuf refresh failed: failed to persist metadata"
// (a verify racing an attest of the same image). The copy is taken from the
// cache cosign would otherwise use (TUF_ROOT, else ~/.sigstore/root, else
// $TMPDIR/.sigstore/root), so trusted metadata versions and a mirror set with
// cosign initialize carry over, and nothing shared is ever written. If mktemp
// or the copy fails, the command runs on the original cache unchanged.
const securityPATHPrefix = `export PATH="$HOME/.local/bin:/usr/local/bin:$PATH" && ` +
	`SC_TUF_SRC="${TUF_ROOT:-${HOME:-${TMPDIR:-/tmp}}/.sigstore/root}" && ` +
	`if SC_TUF_TMP="$(mktemp -d "${TMPDIR:-/tmp}/sc-tuf.XXXXXX" 2>/dev/null)"; then ` +
	`if [ ! -d "$SC_TUF_SRC" ] || cp -R "$SC_TUF_SRC/." "$SC_TUF_TMP/" 2>/dev/null; then ` +
	`export TUF_ROOT="$SC_TUF_TMP"; trap 'rm -rf -- "$SC_TUF_TMP"' EXIT; trap 'exit 130' INT; trap 'exit 143' TERM; ` +
	`else rm -rf -- "$SC_TUF_TMP"; fi; fi && `

// buildShellCommand constructs a shell command string from args with PATH prefix
// and shell quoting. Used by all security local.Command resources.
func buildShellCommand(args []string, suffix string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	cmd := securityPATHPrefix + strings.Join(quoted, " ")
	if suffix != "" {
		cmd += " " + suffix
	}
	return cmd
}

// newSecurityCommand creates a Pulumi local.Command that runs a shell command
// derived from the image digest reference. Reduces boilerplate across sign,
// verify, sbom, provenance commands that all follow the same pattern.
func newSecurityCommand(
	ctx *sdk.Context,
	name string,
	imageRef sdk.StringOutput,
	buildArgs func(img string) []string,
	suffix string,
	env sdk.StringMap,
	deps []sdk.Resource,
) (*local.Command, error) {
	return local.NewCommand(ctx, name, &local.CommandArgs{
		Create: imageRef.ApplyT(func(img string) string {
			return buildShellCommand(buildArgs(img), suffix)
		}).(sdk.StringOutput),
		Environment: env,
	}, sdk.DependsOn(deps))
}

// resolveStringArg extracts a string from an interface{} value that may be
// either a string or a *string. Needed because sdk.All may pass through
// *string values (from sdk.StringPtr in RegistryArgs) without dereferencing.
func resolveStringArg(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	if p, ok := v.(*string); ok && p != nil {
		return *p
	}
	return ""
}

// --- Registry auth ---

const (
	registryServerEnv = "SC_REGISTRY_SERVER"
	registryAuthEnv   = "SC_REGISTRY_AUTH"
	// registryFallbackHomeEnv overrides the /root fallback directory (tests).
	registryFallbackHomeEnv = "SC_REGISTRY_FALLBACK_HOME"
)

// registryLoginScript writes the credentials in SC_REGISTRY_SERVER and
// SC_REGISTRY_AUTH to ~/.docker/config.json (and /root/.docker as fallback).
// They come from the environment so that the command text, which Pulumi prints
// in every preview diff, never holds the registry token.
const registryLoginScript = `S="$` + registryServerEnv + `" A="$` + registryAuthEnv + `" R="${` + registryFallbackHomeEnv + `:-/root}"; ` +
	`if [ -z "$S" ]; then echo 'WARNING: registry server is empty; docker config not written.'; exit 0; fi; ` +
	`if command -v jq >/dev/null 2>&1; then ` +
	`CREDS=$(jq -nc --arg s "$S" --arg a "$A" '{auths:{($s):{auth:$a}}}'); ` +
	`else ` +
	`CREDS=$(printf '{"auths":{"%s":{"auth":"%s"}}}' "$S" "$A"); ` +
	`fi && ` +
	`mkdir -p "$HOME/.docker" && ` +
	`if [ -f "$HOME/.docker/config.json" ] && command -v jq >/dev/null 2>&1; then ` +
	`jq --arg s "$S" --arg a "$A" '.auths[$s]={"auth":$a}' "$HOME/.docker/config.json" > "$HOME/.docker/config.json.$$" && ` +
	`mv "$HOME/.docker/config.json.$$" "$HOME/.docker/config.json"; ` +
	`else ` +
	`printf '%s' "$CREDS" > "$HOME/.docker/config.json"; ` +
	`fi && ` +
	`if [ "$HOME" != "$R" ]; then ` +
	`mkdir -p "$R/.docker" 2>/dev/null && printf '%s' "$CREDS" > "$R/.docker/config.json" 2>/dev/null || true; ` +
	`fi`

const emptyRegistryPasswordWarning = "echo 'WARNING: Registry password is empty — security tools may fail to authenticate. Check RegistryArgs credential flow.'"

// registryLoginCommand returns the registry-login command; the credentials go
// in its environment (registryAuth).
func registryLoginCommand(password string) string {
	if password == "" {
		return emptyRegistryPasswordWarning
	}
	return registryLoginScript
}

// registryAuth is the docker config "auth" value for the credentials.
func registryAuth(username, password string) string {
	if username == "" {
		username = "_token"
	}
	return base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
}

// --- Signing/verify CLI helpers ---

func signingCLIArgs(cfg *api.SigningDescriptor) []string {
	if cfg == nil {
		return nil
	}
	if cfg.Keyless {
		return []string{"--keyless"}
	}
	if cfg.PrivateKey != "" {
		return []string{"--key", cfg.PrivateKey}
	}
	return nil
}

// verifyProvenanceArgs builds the cosign verify-attestation command for a
// SLSA-v1 provenance attestation. The --type value MUST match what
// `Attacher.Attach` passes to `cosign attest --type` (see
// pkg/security/provenance/attestationType). The two sides used to drift —
// short alias on attest vs. URL on verify — and cosign 3.x's alias rewrite
// turned that drift into a silent attach→verify failure.
func verifyProvenanceArgs(signing *api.SigningDescriptor, img string) []string {
	args := []string{"cosign", "verify-attestation", "--type", provenance.PredicateTypeSLSAV10}
	args = append(args, verifyIdentityArgs(signing)...)
	return append(args, img)
}

// verifyIdentityArgs returns cosign verify/verify-attestation args for identity
// checking. For keyless: --certificate-oidc-issuer + --certificate-identity-regexp.
// For key-based: --key.
func verifyIdentityArgs(signing *api.SigningDescriptor) []string {
	if signing.Keyless && signing.Verify != nil {
		return []string{
			"--certificate-oidc-issuer", signing.Verify.OIDCIssuer,
			"--certificate-identity-regexp", signing.Verify.IdentityRegexp,
		}
	}
	if signing.PublicKey != "" {
		return []string{"--key", signing.PublicKey}
	}
	return nil
}

// --- Environment builders ---

func signingCommandEnvironment(cfg *api.SigningDescriptor) sdk.StringMap {
	if cfg == nil {
		return nil
	}
	env := sdk.StringMap{}
	if cfg.Keyless {
		env["COSIGN_EXPERIMENTAL"] = sdk.String("1")
	}
	if !cfg.Keyless && cfg.PrivateKey != "" {
		env["COSIGN_PASSWORD"] = sdk.ToSecret(cfg.Password).(sdk.StringOutput)
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// verifyCommandEnvironment returns the minimal environment for cosign verify.
// Unlike signingCommandEnvironment, it never includes COSIGN_PASSWORD.
func verifyCommandEnvironment(cfg *api.SigningDescriptor) sdk.StringMap {
	if cfg == nil {
		return nil
	}
	if cfg.Keyless {
		return sdk.StringMap{
			"COSIGN_EXPERIMENTAL": sdk.String("1"),
		}
	}
	return nil
}

func scanCommandEnvironment(cfg *api.ReportingDescriptor) sdk.StringMap {
	if cfg == nil || cfg.DefectDojo == nil || !cfg.DefectDojo.Enabled || cfg.DefectDojo.APIKey == "" {
		return nil
	}
	return sdk.StringMap{
		"DEFECTDOJO_API_KEY": sdk.ToSecret(cfg.DefectDojo.APIKey).(sdk.StringOutput),
	}
}

// --- Path resolvers ---
//
// A configured output.local is a single path, but security operations run once
// per image in the stack. Returning it verbatim made every image write the same
// file, so with two images a concurrent sbom-att could attach the other image's
// SBOM — and the PR comment body and scan results overwrote each other. Each
// resolver therefore disambiguates a configured base path by image, using the
// same appendPathSuffix idiom already applied to per-tool scan output.

func resolveScanOutputPath(security *api.SecurityDescriptor, imageName string) string {
	if security.Scan != nil && security.Scan.Output != nil && security.Scan.Output.Local != "" {
		return appendPathSuffix(security.Scan.Output.Local, safeArtifactName(imageName))
	}
	return ""
}

func resolveToolScanOutputPath(security *api.SecurityDescriptor, imageName, toolName string, split bool) string {
	basePath := resolveScanOutputPath(security, imageName)
	if basePath == "" {
		return ""
	}
	if !split {
		return basePath
	}
	return appendPathSuffix(basePath, toolName)
}

func resolveSBOMOutputPath(security *api.SecurityDescriptor, imageName string) string {
	if security.SBOM != nil && security.SBOM.Output != nil && security.SBOM.Output.Local != "" {
		return appendPathSuffix(security.SBOM.Output.Local, safeArtifactName(imageName))
	}
	return tempArtifactPath("sbom", imageName, "json")
}

func resolveProvenanceOutputPath(security *api.SecurityDescriptor, imageName string) string {
	if security.Provenance != nil && security.Provenance.Output != nil && security.Provenance.Output.Local != "" {
		return appendPathSuffix(security.Provenance.Output.Local, safeArtifactName(imageName))
	}
	return ""
}

func resolveCommentOutputPath(security *api.SecurityDescriptor, imageName string) string {
	if security.Reporting == nil || security.Reporting.PRComment == nil || !security.Reporting.PRComment.Enabled {
		return ""
	}
	if security.Reporting.PRComment.Output != "" {
		return appendPathSuffix(security.Reporting.PRComment.Output, safeArtifactName(imageName))
	}
	return tempArtifactPath("scan-comment", imageName, "md")
}

// safeArtifactName turns an image name into a filename-safe fragment.
func safeArtifactName(imageName string) string {
	return strings.NewReplacer("/", "-", ":", "-", "@", "-", "\\", "-").Replace(imageName)
}

func tempArtifactPath(prefix, imageName, extension string) string {
	return filepath.Join("/tmp", fmt.Sprintf("%s-%s.%s", prefix, safeArtifactName(imageName), extension))
}

func appendPathSuffix(path, suffix string) string {
	ext := filepath.Ext(path)
	if ext == "" {
		return path + "-" + suffix
	}
	return strings.TrimSuffix(path, ext) + "-" + suffix + ext
}

// --- Scan helpers ---

func enabledScanDescriptors(tools []api.ScanToolDescriptor) []api.ScanToolDescriptor {
	enabled := make([]api.ScanToolDescriptor, 0, len(tools))
	for _, tool := range tools {
		if tool.Name == "" {
			continue
		}
		if scanDescriptorEnabled(tool) {
			enabled = append(enabled, tool)
		}
	}
	return enabled
}

func scanDescriptorEnabled(tool api.ScanToolDescriptor) bool {
	if tool.Enabled != nil {
		return *tool.Enabled
	}
	return tool.Required || tool.FailOn != "" || tool.WarnOn != "" || tool.Name != ""
}

func effectiveScanThreshold(global, tool string) string {
	if tool != "" {
		return tool
	}
	return global
}

func appendScanOutputArg(args *[]string, outputPath string) {
	if outputPath == "" {
		return
	}
	*args = append(*args, "--output", outputPath)
}

func appendScanCacheArg(args *[]string, config *api.ScanDescriptor) {
	if config == nil || config.Cache == nil || !config.Cache.Enabled || config.Cache.Dir == "" {
		return
	}
	*args = append(*args, "--cache-dir", config.Cache.Dir)
}

func canUseMergedScanCommand(tools []api.ScanToolDescriptor) bool {
	if len(tools) <= 1 {
		return false
	}
	for _, tool := range tools {
		if tool.Required || tool.FailOn != "" || tool.WarnOn != "" {
			return false
		}
	}
	return true
}

func needsMergedScanArtifacts(security *api.SecurityDescriptor, imageName string) bool {
	if resolveScanOutputPath(security, imageName) != "" {
		return true
	}
	if resolveCommentOutputPath(security, imageName) != "" {
		return true
	}
	return security.Reporting != nil && security.Reporting.DefectDojo != nil && security.Reporting.DefectDojo.Enabled
}

func appendDefectDojoFlags(args []string, config *api.DefectDojoDescriptor) []string {
	args = append(
		args,
		"--upload-defectdojo",
		"--defectdojo-url", config.URL,
		"--defectdojo-auto-create="+fmt.Sprintf("%t", config.AutoCreate),
	)
	if config.EngagementID > 0 {
		args = append(args, "--defectdojo-engagement-id", fmt.Sprintf("%d", config.EngagementID))
	}
	if config.EngagementName != "" {
		args = append(args, "--defectdojo-engagement-name", config.EngagementName)
	}
	if config.ProductID > 0 {
		args = append(args, "--defectdojo-product-id", fmt.Sprintf("%d", config.ProductID))
	}
	if config.ProductName != "" {
		args = append(args, "--defectdojo-product-name", config.ProductName)
	}
	if config.TestType != "" {
		args = append(args, "--defectdojo-test-type", config.TestType)
	}
	if config.Environment != "" {
		args = append(args, "--defectdojo-environment", config.Environment)
	}
	for _, tag := range config.Tags {
		args = append(args, "--defectdojo-tag", tag)
	}
	return args
}

// --- Config validators ---

func signingEnabled(security *api.SecurityDescriptor) bool {
	return security != nil && security.Signing != nil && security.Signing.Enabled
}

func provenanceRegistryOutputEnabled(config *api.ProvenanceDescriptor) bool {
	return config != nil && config.Output != nil && config.Output.Registry
}

func shouldAttachProvenance(config *api.ProvenanceDescriptor) bool {
	return provenanceRegistryOutputEnabled(config)
}

func shouldAttachSBOM(config *api.SBOMDescriptor) bool {
	if config == nil {
		return false
	}
	if config.Output != nil && config.Output.Registry {
		return true
	}
	return config.Attach != nil && config.Attach.Enabled
}

func validateSBOMDescriptor(config *api.SBOMDescriptor) error {
	if config == nil || !config.Enabled {
		return nil
	}
	if config.Attach != nil && config.Attach.Enabled && !config.Attach.Sign {
		return fmt.Errorf("sbom.attach.sign must be true when sbom.attach.enabled=true")
	}
	if config.Output != nil && config.Output.Registry && config.Attach != nil {
		if !config.Attach.Enabled {
			return fmt.Errorf("sbom.attach.enabled=false is not compatible with sbom.output.registry=true")
		}
		if !config.Attach.Sign {
			return fmt.Errorf("sbom.attach.sign=false is not compatible with sbom.output.registry=true")
		}
	}
	return nil
}
