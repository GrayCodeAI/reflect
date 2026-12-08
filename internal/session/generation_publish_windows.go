//go:build windows

package session

import "golang.org/x/sys/windows"

// The final manifest move uses WRITE_THROUGH. Windows does not support
// fsync on directories opened through Go's os.File API.
func syncGenerationDir(string) error { return nil }

func sealGenerationChunks(staged, target string) error {
	_, err := publishGeneration(staged, target, false)
	return err
}

// MoveFileEx without REPLACE_EXISTING claims the slot exclusively. Windows
// does not support Go's directory Sync; WRITE_THROUGH flushes the move.
func publishGeneration(staged, target string, _ bool) (bool, error) {
	from, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return false, err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return false, err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return false, err
	}
	return true, nil
}
