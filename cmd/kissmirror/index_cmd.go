package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func init() {
	register("index", "rebuild the index offline", runIndex)
}

func runIndex(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror index rebuild --data dir [--allow-case-insensitive-fs]"
	if len(args) == 0 || args[0] != "rebuild" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("index rebuild", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "data directory")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *data == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := rebuildIndex(*data, *allow, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return 0
}

// rebuildIndex empties the objects table and fills it again from the store.
// The statistics are kept. The store's lock makes sure no server is running.
func rebuildIndex(dir string, allowCaseInsensitive bool, stdout, stderr io.Writer) error {
	if _, err := os.Stat(filepath.Join(dir, "kissmirror.json")); err != nil {
		return fmt.Errorf("%s is not a KissMirror data directory (no kissmirror.json)", dir)
	}
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return err
	}
	defer st.Close()
	ix, err := index.Open(filepath.Join(st.Root(), index.FileName))
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := ix.Replaced(); err != nil {
		fmt.Fprintf(stderr, "kissmirror: the index file could not be read and was replaced; its statistics are lost: %v\n", err)
	}
	if err := ix.Reset(); err != nil {
		return err
	}
	n, err := ix.Rebuild(context.Background(), st, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "indexed %d objects\n", n)
	return nil
}
