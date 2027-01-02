package app

import (
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
)

func TestARestartKeepsTheSettingsPagesAddress(t *testing.T) {
	isolateConfig(t)
	token := strings.Repeat("ab", 24)
	_ = os.MkdirAll(configDir(), 0o700)
	if err := os.WriteFile(settingsURLPath(), []byte(fmt.Sprintf("http://127.0.0.1:%d/#t=%s", 45671, token)), 0o600); err != nil {
		t.Fatal(err)
	}
	if port, _ := lastAddress(); port != 0 {
		t.Fatal("an ordinary start took the old address")
	}
	t.Setenv(restartedEnv, "1")
	if port, tok := lastAddress(); port != 45671 || tok != token {
		t.Fatalf("after a restart: %d %s", port, tok)
	}
	if os.Getenv(restartedEnv) != "" {
		t.Fatal("the next start would count as a restart too")
	}
}

func TestTheSettingsPageStartsOnAnotherPortWhenItsOwnIsTaken(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	ln, err := listenSettings(port)
	if err != nil || ln.Addr().(*net.TCPAddr).Port == port {
		t.Fatalf("%v %v", ln, err)
	}
	ln.Close()
}
