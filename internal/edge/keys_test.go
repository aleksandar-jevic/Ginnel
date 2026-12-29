package edge

import (
	"os"
	"strings"
	"testing"
)

func TestKeys(t *testing.T) {
	dir := t.TempDir()
	keys := OpenKeys(dir)
	laptop, err := keys.Add("laptop", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Add("desktop", []string{"shop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Add("laptop", nil); err == nil {
		t.Error("two keys with one name")
	}
	if _, err := keys.Add("lap top", nil); err == nil {
		t.Error("a name with a space")
	}

	check := func(owner, secret string, want bool) {
		t.Helper()
		if _, ok, err := keys.Check(owner, secret); ok != want || err != nil {
			t.Errorf("Check(%s): %v, %v", owner, ok, err)
		}
	}
	check("laptop", laptop, true)
	check("desktop", laptop, false)
	check("laptop", "", false)
	check("", "", false)

	text, _ := os.ReadFile(keys.path)
	if strings.Contains(string(text), laptop) {
		t.Error("the secret is in the file")
	}

	if err := OpenKeys(dir).Revoke("laptop"); err != nil {
		t.Error(err)
	}
	check("laptop", laptop, false)
	if err := keys.Revoke("laptop"); err == nil {
		t.Error("revoked twice")
	}
}
