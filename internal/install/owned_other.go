//go:build !unix

package install

// ownedByUser: ownership is not checked where it is not a Unix owner.
func ownedByUser(string) bool { return true }
