// SPDX-License-Identifier: MIT
// Copyright (c) Simple Container

package git

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
)

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	Expect(err).ToNot(HaveOccurred())
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestWriteFileAtomicReplacesContentAndKeepsMode(t *testing.T) {
	RegisterTestingT(t)
	dir := t.TempDir()
	r := newRepoIn(dir)
	Expect(os.Mkdir(filepath.Join(dir, "cfg"), 0o755)).To(Succeed())
	target := filepath.Join(dir, "cfg", "data.yaml")
	Expect(os.WriteFile(target, []byte("old"), 0o600)).To(Succeed())

	Expect(r.WriteFileAtomic("cfg/data.yaml", []byte("new content"))).To(Succeed())

	got, err := os.ReadFile(target)
	Expect(err).ToNot(HaveOccurred())
	Expect(string(got)).To(Equal("new content"))
	info, err := os.Stat(target)
	Expect(err).ToNot(HaveOccurred())
	Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)), "the mode of the old file is kept")
	Expect(dirEntries(t, filepath.Join(dir, "cfg"))).To(ConsistOf("data.yaml"), "no temporary file is left")
}

func TestWriteFileAtomicCreatesAMissingFile(t *testing.T) {
	RegisterTestingT(t)
	dir := t.TempDir()
	r := newRepoIn(dir)
	Expect(os.Mkdir(filepath.Join(dir, "cfg"), 0o755)).To(Succeed())

	Expect(r.WriteFileAtomic("cfg/data.yaml", []byte("first"))).To(Succeed())

	got, err := os.ReadFile(filepath.Join(dir, "cfg", "data.yaml"))
	Expect(err).ToNot(HaveOccurred())
	Expect(string(got)).To(Equal("first"))
}

// The point of the function: when the new content cannot be put in place, the
// old content is still there, whole.
func TestWriteFileAtomicLeavesTheOldFileWhenItFails(t *testing.T) {
	RegisterTestingT(t)
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	r := newRepoIn(dir)
	cfg := filepath.Join(dir, "cfg")
	Expect(os.Mkdir(cfg, 0o755)).To(Succeed())
	target := filepath.Join(cfg, "data.yaml")
	Expect(os.WriteFile(target, []byte("old and complete"), 0o644)).To(Succeed())
	Expect(os.Chmod(cfg, 0o555)).To(Succeed())
	defer func() { _ = os.Chmod(cfg, 0o755) }()

	Expect(r.WriteFileAtomic("cfg/data.yaml", []byte("new"))).ToNot(Succeed())

	got, err := os.ReadFile(target)
	Expect(err).ToNot(HaveOccurred())
	Expect(string(got)).To(Equal("old and complete"))
	Expect(dirEntries(t, cfg)).To(ConsistOf("data.yaml"))
}

func TestWriteFileAtomicWritesThroughASymlink(t *testing.T) {
	RegisterTestingT(t)
	dir := t.TempDir()
	r := newRepoIn(dir)
	real := filepath.Join(dir, "real.yaml")
	Expect(os.WriteFile(real, []byte("old"), 0o644)).To(Succeed())
	Expect(os.Symlink("real.yaml", filepath.Join(dir, "link.yaml"))).To(Succeed())

	Expect(r.WriteFileAtomic("link.yaml", []byte("new"))).To(Succeed())

	got, err := os.ReadFile(real)
	Expect(err).ToNot(HaveOccurred())
	Expect(string(got)).To(Equal("new"))
	info, err := os.Lstat(filepath.Join(dir, "link.yaml"))
	Expect(err).ToNot(HaveOccurred())
	Expect(info.Mode()&os.ModeSymlink).ToNot(BeZero(), "the link is still a link")
}
