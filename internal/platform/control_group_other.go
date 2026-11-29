//go:build !(darwin && cgo)

package platform

// GroupMembers has no implementation on this build: the members of a process
// group cannot be read, so nothing is attributed to one.
func GroupMembers(int) ([]int, Outcome) { return nil, Failed }
