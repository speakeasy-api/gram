// Command catalogue_check_edits fails when a catalogue version file that
// already exists on the base commit has a consequential change made in place:
// its server URLs (server.remotes) or an auth field. Installations are created
// from a version, so those changes need a new version file instead. CI runs it
// against the pull request's base; locally:
//
//	mise run catalogue:check-edits -base origin/main
//
// It must run from the repository root. The built binary exits 0 when there
// are no in-place consequential changes, 1 when there are, and 2 on git
// errors. Through mise (go run) any failure exits 1, which is all CI needs.
package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing/fstest"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

// entriesPath is the catalogue's entries directory, relative to the
// repository root.
const entriesPath = "server/internal/mcpregistry/catalogue/entries"

func main() {
	base := flag.String("base", "origin/main", "git ref to compare the catalogue against")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, *base, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, base string, stdout, stderr io.Writer) int {
	baseFS, err := gitTree(ctx, base, entriesPath)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "catalogue check-edits:", err)
		return 2
	}
	problems, err := catalogue.CheckEdits(baseFS, os.DirFS(entriesPath))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "catalogue check-edits:", err)
		return 2
	}
	if len(problems) == 0 {
		_, _ = fmt.Fprintf(stdout, "No consequential in-place changes to catalogue versions on %s.\n", base)
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "Catalogue versions changed in place since %s (see server/internal/mcpregistry/catalogue/README.md, Versions):\n", base)
	for _, problem := range problems {
		_, _ = fmt.Fprintln(stderr, "-", problem)
	}
	return 1
}

// gitTree returns the files under dir at ref, with paths relative to dir.
// It is empty when dir does not exist at ref.
func gitTree(ctx context.Context, ref, dir string) (fs.FS, error) {
	if strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("invalid base ref %q", ref)
	}
	listing, err := git(ctx, "ls-tree", "--name-only", ref, "--", dir)
	if err != nil {
		return nil, err
	}
	tree := fstest.MapFS{}
	if len(bytes.TrimSpace(listing)) == 0 {
		return tree, nil
	}
	archive, err := git(ctx, "archive", "--format=tar", ref, "--", dir)
	if err != nil {
		return nil, err
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return tree, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read git archive: %w", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, fmt.Errorf("read %s from git archive: %w", header.Name, err)
		}
		tree[strings.TrimPrefix(header.Name, dir+"/")] = &fstest.MapFile{Data: data, Mode: 0, ModTime: header.ModTime, Sys: nil}
	}
}

func git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git subcommands; only the ref and path vary.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
