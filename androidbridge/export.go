package androidbridge

import (
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

//go:embed android/*.kt
var kotlinTemplates embed.FS

// KotlinSource is one manifest entry. SHA256 covers the exact bytes to write.
type KotlinSource struct {
	Name   string
	SHA256 string
	Data   []byte `json:"-"`
}

var packageSegment = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// KotlinSources returns a filename-sorted offline export from the pinned SDK module.
// Only the namespace is substituted. Hosts supplying their own service can select
// identityOnly for the certificate and provider files. Manifest wiring stays local.
// Marshal the result as JSON for a digest manifest and compare Data byte for byte in CI.
func KotlinSources(namespace string, identityOnly bool) ([]KotlinSource, error) {
	const keywords = " as break class continue do else false for fun if in interface is null object package return super this throw true try typealias typeof val var when while "
	for part := range strings.SplitSeq(namespace, ".") {
		if !packageSegment.MatchString(part) || strings.Contains(keywords, " "+part+" ") {
			return nil, errors.New("androidbridge: invalid Kotlin package")
		}
	}
	var files []KotlinSource
	for _, name := range []string{"MyGoBridgeClient.kt", "MyGoCertAllowlist.kt", "MyGoIdentityProvider.kt", "MyGoNetworkSnapshot.kt"} {
		if identityOnly && (name == "MyGoBridgeClient.kt" || name == "MyGoNetworkSnapshot.kt") {
			continue
		}
		raw, err := kotlinTemplates.ReadFile("android/" + name)
		if err != nil {
			return nil, err
		}
		body, ok := strings.CutPrefix(strings.ReplaceAll(string(raw), "\r\n", "\n"), "package dev.mygo\n")
		if !ok {
			return nil, errors.New("androidbridge: unexpected template header")
		}
		data := []byte("package " + namespace + "\n" + body)
		files = append(files, KotlinSource{Name: name, Data: data, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	return files, nil
}
