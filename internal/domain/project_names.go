package domain

import "fmt"

// PickFreeProjectName returns preferred when it is not in taken, otherwise the
// lowest "<preferred>-N" (starting at 2) absent from both taken and reserved.
func PickFreeProjectName(preferred string, taken, reserved map[string]struct{}) string {
	if _, exists := taken[preferred]; !exists {
		return preferred
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", preferred, suffix)
		if _, exists := taken[candidate]; exists {
			continue
		}
		if _, exists := reserved[candidate]; exists {
			continue
		}
		return candidate
	}
}
