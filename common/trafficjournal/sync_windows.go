//go:build windows

package trafficjournal

// Windows does not support syncing an opened directory through os.File.
func syncDir(string) error { return nil }
