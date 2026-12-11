package install

import (
	"strings"
	"sync"
)

// Installer output can contain registry credentials. Only fixed diagnostic
// categories are retained; the output itself is never copied anywhere.
var diagnosticCategories = []string{"unauthorized", "connection", "dns", "rate limit", "certificate", "network", "permission denied", "authentication", "401", "403", "404", "429", "timed out", "device or resource busy", "read-only file system", "operation not permitted", "no such file", "permission", "invalid argument"}

type diagnostic struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (d *diagnostic) Write(b []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	text := strings.ToLower(string(b))
	for _, s := range diagnosticCategories {
		if strings.Contains(text, s) {
			d.seen[s] = true
		}
	}
	return len(b), nil
}

func (d *diagnostic) Summary() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, s := range diagnosticCategories {
		if d.seen[s] {
			out = append(out, s)
		}
	}
	return strings.Join(out, ", ")
}
