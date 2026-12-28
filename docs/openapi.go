// Package docs embeds the checked-in OpenAPI documents in Owl's binary.
package docs

import (
	"embed"
	"io/fs"
	"strings"
)

//go:embed api/*.go.yaml
var openAPI embed.FS

// OpenAPIFiles lists only the embedded API documents.
func OpenAPIFiles() []string {
	entries, err := fs.ReadDir(openAPI, "api")
	if err != nil {
		panic(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go.yaml") {
			names = append(names, entry.Name())
		}
	}
	return names
}

// ReadOpenAPI reads an embedded document by its exact listed name.
func ReadOpenAPI(name string) ([]byte, error) {
	for _, file := range OpenAPIFiles() {
		if name == file {
			return openAPI.ReadFile("api/" + file)
		}
	}
	return nil, fs.ErrNotExist
}
