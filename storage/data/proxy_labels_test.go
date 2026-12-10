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

package data

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/gorse-io/gorse/protocol"
	"github.com/gorse-io/gorse/storage"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type labelsPatchTestStore struct {
	Database
	want LabelsPatch
}

func (s labelsPatchTestStore) check(entity, id string, patch LabelsPatch) error {
	kind, scenario, ok := strings.Cut(id, "/")
	if !ok || kind != entity || patch.MaxSize != s.want.MaxSize || !bytes.Equal(patch.Document, s.want.Document) {
		return fmt.Errorf("unexpected %s patch: id=%q patch=%+v", entity, id, patch)
	}
	switch scenario {
	case "ok":
		return nil
	case "missing":
		return fmt.Errorf("missing record: %w", storage.ErrNotFound)
	case "invalid":
		return fmt.Errorf("bad document: %w", ErrInvalidLabelsPatch)
	case "large":
		return fmt.Errorf("over limit: %w", ErrLabelsTooLarge)
	case "conflict":
		return fmt.Errorf("changed: %w", ErrLabelsConflict)
	case "unavailable":
		return status.Error(codes.ResourceExhausted, "backend quota")
	default:
		return fmt.Errorf("unexpected id: %q", id)
	}
}

func (s labelsPatchTestStore) PatchUserLabels(_ context.Context, id string, patch LabelsPatch) error {
	return s.check("user", id, patch)
}

func (s labelsPatchTestStore) PatchItemLabels(_ context.Context, id string, patch LabelsPatch) error {
	return s.check("item", id, patch)
}

func TestProxyPatchLabels(t *testing.T) {
	patch := LabelsPatch{Document: []byte(`{ "Labels": { "old": null } }`), MaxSize: 98765}
	lis := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	protocol.RegisterDataStoreServer(server, NewProxyServer(labelsPatchTestStore{want: patch}))
	done := make(chan error, 1)
	go func() { done <- server.Serve(lis) }()
	t.Cleanup(func() {
		server.Stop()
		require.NoError(t, <-done)
	})
	conn, err := grpc.NewClient("passthrough:///labels",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	client := NewProxyClient(conn)
	for _, method := range []struct {
		entity string
		call   func(context.Context, string, LabelsPatch) error
	}{{"user", client.PatchUserLabels}, {"item", client.PatchItemLabels}} {
		t.Run(method.entity, func(t *testing.T) {
			for _, tc := range []struct {
				id   string
				want error
			}{
				{"ok", nil},
				{"missing", storage.ErrNotFound},
				{"invalid", ErrInvalidLabelsPatch},
				{"large", ErrLabelsTooLarge},
				{"conflict", ErrLabelsConflict},
			} {
				t.Run(tc.id, func(t *testing.T) {
					err := method.call(t.Context(), method.entity+"/"+tc.id, patch)
					require.ErrorIs(t, err, tc.want)
				})
			}
			// A backend or transport quota failure is not a labels-size violation.
			err := method.call(t.Context(), method.entity+"/unavailable", patch)
			require.Equal(t, codes.ResourceExhausted, status.Code(err))
			require.NotErrorIs(t, err, ErrLabelsTooLarge)
		})
	}
}
