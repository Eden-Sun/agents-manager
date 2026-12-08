package persona

import "fmt"

func Hash(text string) string {
	h := uint64(0xcbf29ce484222325)
	for i := 0; i < len(text); i++ {
		h ^= uint64(text[i])
		h *= 0x100000001b3
	}
	return fmt.Sprintf("fnv1a64:%016x", h)
}
