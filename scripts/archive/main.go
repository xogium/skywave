// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Command archive packs a directory into a .tar.gz or .zip archive whose
// bytes depend only on the files' names, contents and executable bits, so
// that release archives are reproducible. scripts/release.sh uses it.
//
// Usage: go run ./scripts/archive -mtime seconds -o file.tar.gz|file.zip dir
//
// The archive holds dir itself under its base name, then everything in it
// in lexical order. Every entry gets the modification time -mtime (Unix
// seconds), owner and group root (0), and mode 0755 for directories and
// for files with any executable bit, 0644 for other files. Anything but
// directories and regular files is refused.
package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "archive: %v\n", err)
		os.Exit(1)
	}
}

// run parses the command line and writes the archive.
func run(args []string) error {
	fset := flag.NewFlagSet("archive", flag.ContinueOnError)
	mtime := fset.Int64("mtime", -1, "modification time of every entry, in Unix `seconds`")
	out := fset.String("o", "", "the archive to write, ending in .tar.gz or .zip")
	if err := fset.Parse(args); err != nil {
		return err
	}
	if fset.NArg() != 1 || *out == "" || *mtime < 0 {
		return errors.New("usage: archive -mtime seconds -o file.tar.gz|file.zip dir")
	}
	entries, err := collect(fset.Arg(0))
	if err != nil {
		return err
	}
	return write(*out, entries, time.Unix(*mtime, 0).UTC())
}

// entry is one file or directory to archive.
type entry struct {
	name string // Slash-separated path inside the archive; directories end in a slash.
	path string // Path on disk.
	mode fs.FileMode
	dir  bool
}

// collect lists dir and everything in it in lexical order, named relative
// to dir's parent.
func collect(dir string) ([]entry, error) {
	dir = filepath.Clean(dir)
	parent := filepath.Dir(dir)
	var entries []entry
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(parent, path)
		if err != nil {
			return fmt.Errorf("could not name %s relative to %s: %w", path, parent, err)
		}
		name := filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			entries = append(entries, entry{name: name + "/", path: path, mode: 0o755, dir: true})
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return fmt.Errorf("could not read the mode of %s: %w", path, err)
			}
			mode := fs.FileMode(0o644)
			if info.Mode().Perm()&0o111 != 0 {
				mode = 0o755
			}
			entries = append(entries, entry{name: name, path: path, mode: mode})
		default:
			return fmt.Errorf("%s is neither a directory nor a regular file, so it cannot be archived reproducibly", path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// write creates the archive out, choosing its format by extension.
func write(out string, entries []entry, mtime time.Time) (err error) {
	var pack func(io.Writer, []entry, time.Time) error
	switch {
	case strings.HasSuffix(out, ".tar.gz"):
		pack = writeTarGz
	case strings.HasSuffix(out, ".zip"):
		pack = writeZip
	default:
		return fmt.Errorf("the archive name %s ends in neither .tar.gz nor .zip", out)
	}
	f, err := os.Create(out) //nolint:gosec // The path comes from the release script's command line.
	if err != nil {
		return fmt.Errorf("could not create %s: %w", out, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("could not close %s: %w", out, cerr)
		}
	}()
	w := bufio.NewWriter(f)
	if err := pack(w, entries, mtime); err != nil {
		return fmt.Errorf("could not write %s: %w", out, err)
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("could not write %s: %w", out, err)
	}
	return nil
}

// writeTarGz writes entries as a gzip-compressed tar archive. The gzip
// header carries no file name or time.
func writeTarGz(w io.Writer, entries []entry, mtime time.Time) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:    e.name,
			Mode:    int64(e.mode),
			ModTime: mtime,
			Uname:   "root",
			Gname:   "root",
			Format:  tar.FormatPAX,
		}
		if e.dir {
			hdr.Typeflag = tar.TypeDir
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			continue
		}
		hdr.Typeflag = tar.TypeReg
		if err := copyFile(e.path, func(size int64) (io.Writer, error) {
			hdr.Size = size
			return tw, tw.WriteHeader(hdr)
		}); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// writeZip writes entries as a zip archive compressed with deflate.
func writeZip(w io.Writer, entries []entry, mtime time.Time) error {
	zw := zip.NewWriter(w)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Modified: mtime, Method: zip.Deflate}
		if e.dir {
			hdr.Method = zip.Store
			hdr.SetMode(fs.ModeDir | e.mode)
			if _, err := zw.CreateHeader(hdr); err != nil {
				return err
			}
			continue
		}
		hdr.SetMode(e.mode)
		if err := copyFile(e.path, func(int64) (io.Writer, error) {
			return zw.CreateHeader(hdr)
		}); err != nil {
			return err
		}
	}
	return zw.Close()
}

// copyFile opens path, calls start with its size to get the writer for
// its entry, and copies the file into it.
func copyFile(path string, start func(size int64) (io.Writer, error)) (err error) {
	f, err := os.Open(path) //nolint:gosec // A file under the directory being archived.
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	w, err := start(info.Size())
	if err != nil {
		return err
	}
	n, err := io.Copy(w, f)
	if err != nil {
		return err
	}
	if n != info.Size() {
		return fmt.Errorf("%s changed size while it was archived", path)
	}
	return nil
}
