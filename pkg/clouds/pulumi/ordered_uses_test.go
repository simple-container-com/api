package pulumi

import (
	"testing"

	. "github.com/onsi/gomega"
)

type usesCfg []string

func (u usesCfg) Uses() []string { return u }

func TestOrderedUsesKeepsDeclarationOrder(t *testing.T) {
	RegisterTestingT(t)
	decl := usesCfg{"postgres", "documents-storage", "cache", "queue", "search", "mailer", "sc-notifier", "sc-observatory", "postgres", "sc-backup"}
	want := []string{"postgres", "documents-storage", "cache", "queue", "search", "mailer", "sc-notifier", "sc-observatory", "sc-backup"}
	for i := 0; i < 50; i++ {
		Expect(orderedUses(decl)).To(Equal(want))
	}
}

func TestOrderedUsesNotResourceAware(t *testing.T) {
	RegisterTestingT(t)
	Expect(orderedUses(struct{}{})).To(BeNil())
}
