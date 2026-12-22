package hostbridge

import "os"

// openNoFollow opens path for reading. Windows has no O_NOFOLLOW; readFile checks the opened file against the one it
// saw (os.SameFile) and that it is a regular file.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
