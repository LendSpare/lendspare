package app

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// A syntax error in the page's one inline script leaves the settings page blank on every computer
// (an unescaped apostrophe in a label did, once).
func TestSettingsPageScriptParses(t *testing.T) {
	scripts := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch((&settingsServer{}).page(), -1)
	if len(scripts) == 0 {
		t.Fatal("the page has no script")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is needed to check the script")
		}
		t.Skip("node is not installed")
	}
	for _, s := range scripts {
		cmd := exec.Command(node, "--check", "-")
		cmd.Stdin = strings.NewReader(s[1])
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("the page's script does not parse: %v\n%s", err, out)
		}
	}
}
