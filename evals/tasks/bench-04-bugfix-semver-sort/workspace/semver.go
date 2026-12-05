package semver

import "sort"

func SortVersions(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
