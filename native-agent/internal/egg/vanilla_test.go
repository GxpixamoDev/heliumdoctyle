package egg

import "testing"

func TestVanillaLaunchVariables(t *testing.T) {
	for _, name := range []string{"../server.jar", "-option.jar", "two files.jar", "server.jar\n", "file.zip"} {
		if (Launch{Jar: name, Port: 25565}).Valid() {
			t.Errorf("accepted invalid jar %q", name)
		}
	}
	if !(Launch{Jar: "my-server_1.21.jar", Port: 25570}).Valid() {
		t.Fatal("rejected supported variables")
	}
	r := Request{Launch: Launch{Jar: "server.jar", Port: 25565}, Version: "1.21.1", Script: Script{Image: "ghcr.io/pelican-eggs/installers:alpine", Entrypoint: "ash", Script: "echo changed"}}
	if r.Validate() == nil {
		t.Fatal("accepted an unreviewed installer")
	}
}
