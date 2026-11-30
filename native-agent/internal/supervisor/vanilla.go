package supervisor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"helium.local/native-agent/internal/egg"
)

// Executed by the workload user within the unit's mount and network namespaces.
func vanillaArgs(args []string) ([]string, error) {
	if len(args) != 3 {
		return nil, errors.New("invalid Vanilla startup")
	}
	port, e := strconv.Atoi(args[2])
	launch := egg.Launch{Jar: args[1], Port: port}
	if e != nil || !launch.Valid() {
		return nil, errors.New("invalid Vanilla variables")
	}
	root, e := os.OpenRoot(".")
	if e != nil {
		return nil, e
	}
	defer root.Close()
	f, e := root.OpenFile("server.properties", syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	var b []byte
	if e == nil {
		defer f.Close()
		st, e := f.Stat()
		if e != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			return nil, errors.New("invalid server.properties")
		}
		b, e = io.ReadAll(io.LimitReader(f, (1<<20)+1))
		if e != nil || len(b) > 1<<20 {
			return nil, errors.New("reading server.properties")
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	// Java Properties resolves duplicate keys to the last entry. Preserve other settings.
	var out bytes.Buffer
	for _, line := range strings.Split(string(b), "\n") {
		key, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (key == "server-ip" || key == "server-port" || key == "query.port") {
			continue
		}
		out.WriteString(line + "\n")
	}
	trimmed := bytes.TrimRight(out.Bytes(), "\r\n")
	out.Truncate(len(trimmed))
	fmt.Fprintf(&out, "\n\nserver-ip=\nserver-port=%d\nquery.port=%d\n", port, port)
	if !bytes.Equal(b, out.Bytes()) {
		if e = writeFile(root, "server.properties", fileRequest{Size: int64(out.Len())}, &out); e != nil {
			return nil, e
		}
	}
	return []string{"/usr/lib/jvm/java-21-openjdk-amd64/bin/java", "-Xms128M", "-XX:MaxRAMPercentage=95.0", "-jar", launch.Jar}, nil
}
