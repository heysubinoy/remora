package pipeline

import _ "embed"

// JSONSchema describes remora.yml for editors (yaml-language-server, VS Code).
// The Go parser is authoritative; this schema mirrors it for autocomplete.
//
//go:embed schema.json
var JSONSchema []byte
