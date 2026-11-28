//go:build darwin

package materialize

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unicode"
)

// Spec: §6.6.1 (Folded form) — review round 1 of #272 (M1): on a file
// system that ignores case, each pair of names that the file system
// resolves to one file folds to one value, over every assigned letter,
// mark, number, symbol, punctuation, format character, and space between
// two letters. The test needs such a file system and skips elsewhere,
// because what it checks is the behaviour of the file system.
func TestFoldName_CoversCaseInsensitiveFileSystem(t *testing.T) {
	if testing.Short() {
		t.Skip("creates a file for every assigned code point")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "PROBE")); err != nil {
		t.Skip("the file system of the temporary directory is case-sensitive")
	}
	byIno := map[uint64]string{}
	misses := 0
	for cp := rune(0x20); cp <= 0x10FFFF; cp++ {
		if cp == '/' || !unicode.In(cp, unicode.L, unicode.M, unicode.N, unicode.S, unicode.P, unicode.Cf, unicode.Zs) {
			continue
		}
		name := "a" + string(cp) + "b"
		p := filepath.Join(dir, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			fi, _ := f.Stat()
			_ = f.Close()
			byIno[fi.Sys().(*syscall.Stat_t).Ino] = name
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if prev := byIno[fi.Sys().(*syscall.Stat_t).Ino]; FoldName(prev) != FoldName(name) {
			misses++
			if misses <= 20 {
				t.Errorf("the file system resolves %+q and %+q to one name; FoldName gives %+q and %+q", prev, name, FoldName(prev), FoldName(name))
			}
		}
	}
}

// Spec: §6.6.1 (Folded form) — review round 2 of #272: on a file system
// that ignores case, each pair of names that differ in a base letter
// followed by a combining mark, which the sweep of single code points
// misses, and that the file system resolves to one file, folds to one
// value. The bases are the Latin, Greek, and Cyrillic letters, and the marks
// those of the Combining Diacritical Marks block and U+0345.
func TestFoldName_CoversCaseInsensitiveFileSystemPairs(t *testing.T) {
	if testing.Short() {
		t.Skip("creates a file for every pair")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "PROBE")); err != nil {
		t.Skip("the file system of the temporary directory is case-sensitive")
	}
	var bases []rune
	for r := rune(0x41); r <= 0x24F; r++ {
		if unicode.IsLetter(r) {
			bases = append(bases, r)
		}
	}
	for r := rune(0x386); r <= 0x4FF; r++ {
		if unicode.IsLetter(r) {
			bases = append(bases, r)
		}
	}
	var marks []rune
	for r := rune(0x300); r <= 0x36F; r++ {
		marks = append(marks, r)
	}
	marks = append(marks, 0x345)
	byIno := map[uint64]string{}
	misses := 0
	for _, b := range bases {
		for _, m := range marks {
			name := "a" + string([]rune{b, m}) + "b"
			p := filepath.Join(dir, name)
			f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if err == nil {
				fi, _ := f.Stat()
				_ = f.Close()
				byIno[fi.Sys().(*syscall.Stat_t).Ino] = name
				continue
			}
			if !errors.Is(err, fs.ErrExist) {
				continue
			}
			fi, err := os.Stat(p)
			if err != nil {
				continue
			}
			if prev := byIno[fi.Sys().(*syscall.Stat_t).Ino]; FoldName(prev) != FoldName(name) {
				misses++
				if misses <= 20 {
					t.Errorf("the file system resolves %+q and %+q to one name; FoldName gives %+q and %+q", prev, name, FoldName(prev), FoldName(name))
				}
			}
		}
	}
}
