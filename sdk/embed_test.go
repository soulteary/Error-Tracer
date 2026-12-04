package sdk

import (
	"os"
	"strings"
	"testing"
)

func TestBrowserScriptMatchesDistributedClient(t *testing.T) {
	source, err := os.ReadFile("error-tracer.js")
	if err != nil {
		t.Fatal(err)
	}
	client := BrowserScript()
	if client != string(source) || !strings.Contains(client, "root.ErrorTracer = api") {
		t.Fatal("embedded browser script does not expose the distributed client")
	}
}
