package main

import (
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
	"testing"
)

func TestInstallManifest(t *testing.T) {
	if _, err := manifest.Load(manifestJSON); err != nil {
		t.Fatal(err)
	}
}
