package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// maxNameBytes is the longest file name ext4 and APFS accept.
const maxNameBytes = 255

// attachmentFileName reduces an attachment name to a plain file name in the
// current directory. The name is chosen by whoever sent the mail, so it must
// not choose the directory: separators, "..", and absolute paths are cut down
// to their last element, and control characters are dropped. What is left must
// be local on this OS (filepath.IsLocal), which on Windows also rules out
// drive-relative names like "D:x" and reserved names like "NUL". It returns ""
// when nothing usable is left.
func attachmentFileName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(filepath.Base(name))
	if name == "." || !filepath.IsLocal(name) {
		return ""
	}
	return name
}

// createNewFile writes data to a new file called name, or, when that name is
// taken, "stem (1).ext", "stem (2).ext" and so on. O_EXCL makes the create fail
// on any existing entry, symlinks included, so nothing is overwritten and no
// link is followed. Names are shortened to fit maxNameBytes. A file whose write
// or close fails is removed. It returns the name it wrote.
func createNewFile(name string, data []byte) (string, error) {
	ext := filepath.Ext(name)
	if len(ext) > 32 { // not a real extension; don't let it crowd out the stem
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		suffix := ext
		if i > 0 {
			suffix = fmt.Sprintf(" (%d)%s", i, ext)
		}
		candidate := truncateUTF8(stem, maxNameBytes-len(suffix)) + suffix
		f, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			_ = os.Remove(candidate)
			return "", err
		}
		return candidate, nil
	}
	return "", fmt.Errorf("no free file name for %q", name)
}

// truncateUTF8 cuts s to at most n bytes without splitting a character.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
