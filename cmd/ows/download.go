package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// attachmentFileName reduces an attachment name to a plain file name in the
// current directory. The name is chosen by whoever sent the mail, so it must
// not choose the directory: separators, "..", and absolute paths are cut down
// to their last element, and control characters are dropped. It returns ""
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
	switch name {
	case "", ".", "..", "/":
		return ""
	}
	return name
}

// createNewFile writes data to a new file called name, or, when that name is
// taken, "stem (1).ext", "stem (2).ext" and so on. O_EXCL makes the create fail
// on any existing entry, symlinks included, so nothing is overwritten and no
// link is followed. It returns the name it wrote.
func createNewFile(name string, data []byte) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		f, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			_ = os.Remove(candidate)
			return "", writeErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return candidate, nil
	}
	return "", fmt.Errorf("no free file name for %q", name)
}
