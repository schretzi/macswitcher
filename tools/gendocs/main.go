// Command gendocs generates Markdown documentation for the macswitcher CLI
// command tree into the docs/ directory.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/schretzi/macswitcher/internal/app"

	"github.com/spf13/cobra/doc"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "gendocs: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	const outDir = "docs"
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	// Stale pages are removed before the tree is regenerated.
	//
	// GenMarkdownTree only writes, so a renamed or deleted command left its
	// old page behind forever - and `make docs-check` could not catch it,
	// since it compares the working tree against git and an untouched stale
	// file is not a diff. Renaming `observe` to `tui` left
	// docs/macswitcher_observe.md documenting a command that no longer exists,
	// which is worse than having no page at all.
	if err := removeGeneratedPages(outDir); err != nil {
		return err
	}
	return doc.GenMarkdownTree(app.Root(), outDir)
}

// removeGeneratedPages deletes the pages this tool owns: top-level
// macswitcher*.md files and nothing else, so anything hand-written in docs/
// survives.
func removeGeneratedPages(outDir string) error {
	matches, err := filepath.Glob(filepath.Join(outDir, "macswitcher*.md"))
	if err != nil {
		return fmt.Errorf("list generated pages: %w", err)
	}
	for _, path := range matches {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove stale page %s: %w", path, err)
		}
	}
	return nil
}
