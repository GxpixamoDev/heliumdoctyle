package supervisor

import (
	"bytes"
	"os"
	"reflect"
	"testing"
)

func TestVanillaStartupConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("server.properties", []byte("motd=test world\nserver-port=25565\nquery.port=25565\n"), 0600); err != nil {
		t.Fatal(err)
	}
	input := []string{"vanilla-java21", "custom.jar", "25573"}
	argv, err := vanillaArgs(input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(argv[1:], []string{"-Xms128M", "-XX:MaxRAMPercentage=95.0", "-jar", "custom.jar"}) {
		t.Fatalf("unexpected Java invocation %v", argv)
	}
	read := func() []byte {
		b, err := os.ReadFile("server.properties")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	first := read()
	for _, line := range []string{"motd=test world\n", "server-port=25573\n", "query.port=25573\n"} {
		if !bytes.Contains(first, []byte(line)) {
			t.Errorf("missing property %q", line)
		}
	}
	if _, err = vanillaArgs(input); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, read()) {
		t.Fatal("repeated startup changed properties")
	}
}
