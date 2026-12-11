package history

import (
	"golang.org/x/sys/windows"
	"nebula/internal/engine"
)

func claim(path string) (func(), error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// A zero share mode makes the handle exclusive for its entire lifetime.
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE|windows.DELETE, 0, nil,
		windows.CREATE_NEW, windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err == windows.ERROR_SHARING_VIOLATION || err == windows.ERROR_FILE_EXISTS {
		return nil, engine.ErrConflict
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}
