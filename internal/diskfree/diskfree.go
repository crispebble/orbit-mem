// Package diskfree says how much room a disk has left.
package diskfree

// Of is how many bytes this user can still write in the folder dir, which must be there. errors.ErrUnsupported on a system it
// cannot ask (one no release is made for).
func Of(dir string) (int64, error) { return of(dir) }
