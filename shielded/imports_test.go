package shielded

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// TestRootPackageDoesNotImportShielded pins the package boundary: nothing in
// tronlib may import this package (in particular not the root facade), so
// ordinary users never compile tron-zksnark or gnark-crypto. The root's
// transitive import graph is loaded from source, like
// internal/compilecheck does for tron.
func TestRootPackageDoesNotImportShielded(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps,
		Dir:  "..",
	}, "github.com/kslamph/tronlib/v2")
	require.NoError(t, err)
	require.Len(t, pkgs, 1)

	visited := map[string]bool{}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		visited[p.PkgPath] = true
	})

	// Positive control: the load really walked the facade's graph.
	assert.True(t, visited["github.com/kslamph/tronlib/v2/token"], "root graph not loaded: %v", visited)
	assert.False(t, visited["github.com/kslamph/tronlib/v2/shielded"])
	for path := range visited {
		assert.NotContains(t, path, "tron-zksnark", "root graph contains %s", path)
		assert.NotContains(t, path, "gnark-crypto", "root graph contains %s", path)
	}
}
