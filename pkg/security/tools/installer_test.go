// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package tools

import (
	"context"
	"os"
	"testing"

	. "github.com/onsi/gomega"
)

func TestNewToolInstaller(t *testing.T) {
	RegisterTestingT(t)

	installer := NewToolInstaller()
	Expect(installer).ToNot(BeNil())
	Expect(installer.registry).ToNot(BeNil())
}

func TestToolInstallerListAvailableTools(t *testing.T) {
	RegisterTestingT(t)

	installer := NewToolInstaller()
	tools := installer.ListAvailableTools()

	Expect(tools).ToNot(BeEmpty())

	// Check for expected tools
	toolNames := make(map[string]bool)
	for _, tool := range tools {
		toolNames[tool.Name] = true
	}

	expectedTools := []string{"cosign", "syft", "grype", "trivy"}
	for _, expected := range expectedTools {
		Expect(toolNames[expected]).To(BeTrue(), "Expected tool %s to be in available tools", expected)
	}
}

func TestToolInstallerGetInstallURL(t *testing.T) {
	RegisterTestingT(t)

	installer := NewToolInstaller()

	tests := []struct {
		toolName string
		wantErr  bool
	}{
		{"cosign", false},
		{"syft", false},
		{"grype", false},
		{"trivy", false},
		{"nonexistent", true},
	}

	for _, tt := range tests {
		t.Run(tt.toolName, func(t *testing.T) {
			RegisterTestingT(t)
			url, err := installer.GetInstallURL(tt.toolName)
			if tt.wantErr {
				Expect(err).To(HaveOccurred())
			} else {
				Expect(err).ToNot(HaveOccurred())
				Expect(url).ToNot(BeEmpty())
			}
		})
	}
}

func TestToolInstallerIsToolAvailable(t *testing.T) {
	RegisterTestingT(t)

	installer := NewToolInstaller()
	ctx := context.Background()

	// Unknown tool should never be available
	Expect(installer.IsToolAvailable(ctx, "nonexistent-tool-that-does-not-exist")).To(BeFalse())

	// Known tools: result depends on system state, but should not panic
	_ = installer.IsToolAvailable(ctx, "cosign")
}

func TestToolInstallerGetToolCommand(t *testing.T) {
	RegisterTestingT(t)

	installer := NewToolInstaller()

	tests := []struct {
		toolName string
		want     string
		wantErr  bool
	}{
		{"cosign", "cosign", false},
		{"syft", "syft", false},
		{"nonexistent", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.toolName, func(t *testing.T) {
			RegisterTestingT(t)
			cmd, err := installer.GetToolCommand(tt.toolName)
			if tt.wantErr {
				Expect(err).To(HaveOccurred())
			} else {
				Expect(err).ToNot(HaveOccurred())
				Expect(cmd).To(Equal(tt.want))
			}
		})
	}
}

func TestToolRegistryGetTool(t *testing.T) {
	RegisterTestingT(t)

	registry := NewToolRegistry()

	tool, err := registry.GetTool("cosign")
	Expect(err).ToNot(HaveOccurred())
	Expect(tool.Name).To(Equal("cosign"))
	Expect(tool.Command).ToNot(BeEmpty())
	Expect(tool.MinVersion).ToNot(BeEmpty())
	Expect(tool.InstallURL).ToNot(BeEmpty())
}

func TestToolRegistryHasTool(t *testing.T) {
	RegisterTestingT(t)

	registry := NewToolRegistry()

	tests := []struct {
		name string
		want bool
	}{
		{"cosign", true},
		{"syft", true},
		{"grype", true},
		{"trivy", true},
		{"nonexistent", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			RegisterTestingT(t)
			Expect(registry.HasTool(tt.name)).To(Equal(tt.want))
		})
	}
}

func TestToolRegistryCount(t *testing.T) {
	RegisterTestingT(t)

	registry := NewToolRegistry()
	Expect(registry.Count()).To(BeNumerically(">=", 4))
}

func TestToolRegistryGetToolsByCategory(t *testing.T) {
	RegisterTestingT(t)

	registry := NewToolRegistry()

	tests := []struct {
		category    string
		expectedMin int
		shouldHave  []string
	}{
		{"signing", 1, []string{"cosign"}},
		{"sbom", 1, []string{"syft"}},
		{"scan", 2, []string{"grype", "trivy"}},
	}

	for _, tt := range tests {
		t.Run(tt.category, func(t *testing.T) {
			RegisterTestingT(t)
			tools := registry.GetToolsByCategory(tt.category)
			Expect(len(tools)).To(BeNumerically(">=", tt.expectedMin))

			toolNames := make(map[string]bool)
			for _, tool := range tools {
				toolNames[tool.Name] = true
			}

			for _, expected := range tt.shouldHave {
				Expect(toolNames[expected]).To(BeTrue(), "Expected tool %s in category %s", expected, tt.category)
			}
		})
	}
}

func TestToolRegistryRegisterAndUnregister(t *testing.T) {
	RegisterTestingT(t)

	registry := NewToolRegistry()

	customTool := ToolMetadata{
		Name:        "custom-tool",
		Command:     "custom",
		MinVersion:  "1.0.0",
		InstallURL:  "https://example.com/install",
		Description: "Custom security tool",
		VersionFlag: "version",
	}

	// Register
	registry.Register(customTool)
	Expect(registry.HasTool("custom-tool")).To(BeTrue())

	// Unregister
	registry.Unregister("custom-tool")
	Expect(registry.HasTool("custom-tool")).To(BeFalse())
}

func TestInstallIfMissingChecksVersion(t *testing.T) {
	RegisterTestingT(t)

	installer := NewToolInstaller()
	ctx := context.Background()

	// Register a fake tool that resolves to a binary almost certainly already
	// on PATH ("sh") but with a MinVersion the GNU coreutils-ish output won't
	// satisfy. Prior to the fix, InstallIfMissing returned nil because the
	// command was found in PATH — version was never compared. With the fix
	// it must reject and attempt install (which then fails because there's
	// no pinned release for "fake-versioned-tool" — exactly the surfacing
	// behavior we want).
	installer.registry.Register(ToolMetadata{
		Name:        "fake-versioned-tool",
		Command:     "sh",
		MinVersion:  "999.999.999",
		InstallURL:  "https://example.com/never-installed",
		Description: "version-gate regression guard",
		VersionFlag: "--version",
	})
	defer installer.registry.Unregister("fake-versioned-tool")

	err := installer.InstallIfMissing(ctx, "fake-versioned-tool")
	// We expect a non-nil error: either the version-check rejection
	// propagates, or it falls through to the install branch and the
	// installer returns its own "unknown tool" error. The point of the
	// assertion is that we no longer get a silent nil return.
	Expect(err).To(HaveOccurred(),
		"InstallIfMissing must NOT silently accept a tool that does not meet MinVersion")
}

func TestPrependToPath(t *testing.T) {
	RegisterTestingT(t)

	// Codex review caught that the prior "append installDir if missing"
	// logic left stale binaries winning when installDir was already on
	// PATH after the stale location. After the fix, installDir must
	// always end up at the FRONT of PATH, with any prior occurrence
	// removed (not duplicated).
	sep := string(os.PathListSeparator)

	tests := []struct {
		name        string
		installDir  string
		currentPath string
		want        string
	}{
		{
			name:        "installDir not on PATH — prepended",
			installDir:  "/home/u/.local/bin",
			currentPath: "/usr/local/bin" + sep + "/usr/bin",
			want:        "/home/u/.local/bin" + sep + "/usr/local/bin" + sep + "/usr/bin",
		},
		{
			name:        "installDir already last — moved to front (regression guard)",
			installDir:  "/home/u/.local/bin",
			currentPath: "/usr/bin" + sep + "/home/u/.local/bin",
			want:        "/home/u/.local/bin" + sep + "/usr/bin",
		},
		{
			name:        "installDir already first — kept first, no duplication",
			installDir:  "/usr/local/bin",
			currentPath: "/usr/local/bin" + sep + "/usr/bin",
			want:        "/usr/local/bin" + sep + "/usr/bin",
		},
		{
			name:        "POSIX empty entries (CWD) preserved, not stripped",
			installDir:  "/usr/local/bin",
			currentPath: sep + "/usr/bin" + sep + sep,
			want:        "/usr/local/bin" + sep + sep + "/usr/bin" + sep + sep,
		},
		{
			name:        "substring lookalike NOT collapsed (/usr/local/binutils preserved)",
			installDir:  "/usr/local/bin",
			currentPath: "/usr/local/binutils" + sep + "/usr/local/bin",
			want:        "/usr/local/bin" + sep + "/usr/local/binutils",
		},
		{
			name:        "trailing slash on existing PATH entry still deduped",
			installDir:  "/usr/local/bin",
			currentPath: "/usr/bin" + sep + "/usr/local/bin/",
			want:        "/usr/local/bin" + sep + "/usr/bin",
		},
		{
			name:        "trailing slash on installDir still deduped",
			installDir:  "/usr/local/bin/",
			currentPath: "/usr/bin" + sep + "/usr/local/bin",
			want:        "/usr/local/bin/" + sep + "/usr/bin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			RegisterTestingT(t)
			Expect(prependToPath(tt.installDir, tt.currentPath)).To(Equal(tt.want))
		})
	}
}
