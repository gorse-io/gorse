// Copyright 2026 gorse Project Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"sync"
	"testing"
	"time"

	"github.com/gorse-io/gorse/config"
	"github.com/gorse-io/gorse/dataset"
	"github.com/gorse-io/gorse/model/cf"
	"github.com/gorse-io/gorse/storage/data"
	"github.com/stretchr/testify/require"
)

func TestEmbeddingCosineRanking(t *testing.T) {
	for _, tc := range []struct {
		name          string
		target, other []float32
	}{
		{"direction over distance", []float32{10, 0}, []float32{2, 1}},
		{"direction over magnitude", []float32{0.1, 0}, []float32{1, 0.1}},
		{"skip zero candidate", []float32{-2, 0}, []float32{0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dataset.NewDataset(time.Time{}, 1, 4)
			d.AddUser(data.User{UserId: "u"})
			for id, v := range map[string][]float32{"shot": {1, 0}, "zero shot": {0, 0}, "target": tc.target, "other": tc.other} {
				d.AddItem(data.Item{ItemId: id, Labels: v})
			}
			for i, id := range []string{"shot", "zero shot", "target"} {
				d.AddFeedback("u", id, time.Unix(int64(i), 0))
			}
			train, test := d.SplitLatest(2)
			var scores sync.Map
			EvaluateEmbedding(&config.Config{}, train, test, "item.Labels", "", 1, 1, &scores)
			score, ok := scores.Load(" (2)")
			require.True(t, ok)
			require.Equal(t, float32(1), score.(cf.Score).Recall)
		})
	}
}
