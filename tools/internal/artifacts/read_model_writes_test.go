// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestReadModelWriteAnalyzerReportsWritesToBackedReadModels(t *testing.T) {
	for name, value := range map[string]string{"models": "app.Configured", "collections": "people"} {
		if err := ReadModelWriteAnalyzer.Flags.Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = ReadModelWriteAnalyzer.Flags.Set("models", "")
		_ = ReadModelWriteAnalyzer.Flags.Set("collections", "")
	})
	directory, err := filepath.Abs(filepath.Join("testdata", "readmodelwrites"))
	if err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, directory, ReadModelWriteAnalyzer, "models", "app")
}
