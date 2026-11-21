package config

import (
	"os"
	"testing"
)

func FuzzParse(f *testing.F) {
	// Seed with example config if present
	if data, err := os.ReadFile("../../configs/proxy.example.yaml"); err == nil {
		f.Add(data)
	}

	// Seed with minimal valid config
	f.Add([]byte(`
listen:
  http: ":8080"
upstreams:
  - name: test
    scheme: http
    balancer: least_conn
    backends: ["http://127.0.0.1:8080"]
routes:
  - match:
      path_prefix: "/"
    upstream: test
`))

	// Seed with corrupted / edge-case inputs
	f.Add([]byte(``))
	f.Add([]byte(`invalid: [yaml: {`))
	f.Add([]byte(`null`))
	f.Add([]byte(`12345`))
	f.Add([]byte(`scheme: h2c`))
	f.Add([]byte(`algorithm: sliding_window`))

	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := ParseBytes(data)
		if err != nil {
			return
		}
		// If parse succeeded, compilation must also not panic
		_, _ = Compile(cfg)
	})
}
