package main

import (
	"io/fs"
	"testing"
)

func TestLoadWebUIFS(t *testing.T) {
	t.Run("default loads embedded webui", func(t *testing.T) {
		t.Setenv("GB_DEBUG", "")
		distFS, err := loadWebUIFS()
		if err != nil {
			t.Fatalf("loadWebUIFS() error = %v", err)
		}
		if distFS == nil {
			t.Fatal("loadWebUIFS() = nil, want non-nil fs.FS")
		}
		if _, err := fs.Stat(distFS, "index.html"); err != nil {
			t.Errorf("embedded webui missing index.html: %v", err)
		}
	})

	t.Run("GB_DEBUG skips loading webui", func(t *testing.T) {
		t.Setenv("GB_DEBUG", "1")
		distFS, err := loadWebUIFS()
		if err != nil {
			t.Fatalf("loadWebUIFS() error = %v", err)
		}
		if distFS != nil {
			t.Errorf("loadWebUIFS() with GB_DEBUG = %v, want nil", distFS)
		}
	})
}
