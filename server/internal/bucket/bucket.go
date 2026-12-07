// Package bucket maps (experiment, user) to a sticky variant with no stored assignment.
package bucket

import "hash/fnv"

// Hash returns the FNV-1a 32-bit hash of experimentID + ":" + uid.
// The experiment id is in the key so each experiment reshuffles users.
func Hash(experimentID, uid string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(experimentID + ":" + uid))
	return h.Sum32()
}

// Bucket returns the user's bucket, 0..99.
func Bucket(experimentID, uid string) int {
	return int(Hash(experimentID, uid) % 100)
}

// Assign returns "B" when the user's bucket is below weight, else "A", with the hash and bucket.
func Assign(experimentID, uid string, weight int) (variant string, hash uint32, bucket int) {
	hash = Hash(experimentID, uid)
	bucket = int(hash % 100)
	variant = "A"
	if bucket < weight {
		variant = "B"
	}
	return variant, hash, bucket
}
