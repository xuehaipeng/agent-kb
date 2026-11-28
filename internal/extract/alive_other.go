//go:build !unix

package extract

// processAlive cannot tell here; a reservation lapses at its deadline.
func processAlive(pid int) bool { return true }
