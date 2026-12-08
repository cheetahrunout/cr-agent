package connector

import (
	"errors"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// reLabel is one label of a host name: letters, digits and dashes, not starting or ending with a dash.
var reLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// ParseAddr checks the address of the host's own server, as CR_SERVER or the tray gives it: a host name or an IP address and
// a port, and nothing else. No scheme, path, query, user info or zone is accepted, so the value cannot say more than where to
// dial. It returns the address in a canonical form (the host lowercased, an IPv6 address in brackets).
func ParseAddr(s string) (string, error) {
	if s == "" || len(s) > 262 {
		return "", errors.New("give the server as host:port")
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return "", errors.New("the address holds a space or a character outside plain ASCII")
		}
	}
	if strings.ContainsAny(s, "/@?#%\\") || strings.Contains(s, "://") {
		return "", errors.New("give only host:port, without a scheme, path or user name")
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return "", errors.New("give the server as host:port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", errors.New("the port must be a number from 1 to 65535")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() {
			return "", errors.New("that IP address cannot be dialled")
		}
		return net.JoinHostPort(ip.String(), port), nil
	}
	if strings.Contains(host, ":") || len(host) > 253 {
		return "", errors.New("the host is not a valid name or IP address")
	}
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	for _, l := range labels {
		if !reLabel.MatchString(l) {
			return "", errors.New("the host is not a valid name or IP address")
		}
	}
	// A name of digits and dots alone is an IP address written in a form net.ParseIP refused: never a name.
	if _, err := strconv.Atoi(labels[len(labels)-1]); err == nil {
		return "", errors.New("the host is not a valid name or IP address")
	}
	return net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), port), nil
}

// maxKeyFile is far past any real API key: a larger file is not a key file.
const maxKeyFile = 4096

// ReadKeyFile reads the server's own API key from a file (a Docker secret, or the file the host chose in the tray). The key is
// one line of visible ASCII; spaces and line ends around it are dropped. No error says what the file holds.
func ReadKeyFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New("the server's key file cannot be opened")
	}
	defer f.Close()
	b := make([]byte, maxKeyFile+1)
	n, _ := f.Read(b)
	for n < len(b) {
		m, err := f.Read(b[n:])
		n += m
		if err != nil || m == 0 {
			break
		}
	}
	if n > maxKeyFile {
		return "", errors.New("the server's key file is too large to be a key")
	}
	key := strings.TrimSpace(string(b[:n]))
	clear(b)
	if key == "" {
		return "", errors.New("the server's key file is empty")
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return "", errors.New("the server's key file holds more than one line of plain text")
		}
	}
	return key, nil
}
