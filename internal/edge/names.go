package edge

import (
	"fmt"
	"math/rand/v2"
)

var (
	adjectives = []string{
		"amber", "brisk", "calm", "clever", "copper", "crisp", "dusty", "early", "gentle", "golden",
		"hazel", "ivory", "keen", "lively", "lucky", "mellow", "misty", "narrow", "nimble", "plucky",
		"quiet", "rapid", "rustic", "silver", "sleepy", "steady", "sunny", "tidy", "velvet", "windy",
	}
	nouns = []string{
		"badger", "beacon", "bramble", "brook", "canal", "cobble", "cricket", "curlew", "ferry", "finch",
		"gable", "harbor", "heron", "lantern", "linnet", "maple", "meadow", "otter", "pebble", "plover",
		"quarry", "robin", "sparrow", "spire", "thistle", "timber", "viaduct", "walnut", "willow", "wren",
	}
)

// randomName makes up a name that is easy to read aloud, like quiet-heron-42.
// It is not a secret.
func randomName() string {
	return fmt.Sprintf("%s-%s-%d", adjectives[rand.N(len(adjectives))], nouns[rand.N(len(nouns))], 10+rand.N(90))
}
