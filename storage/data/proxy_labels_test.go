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
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gorse-io/gorse/protocol"
	"github.com/gorse-io/gorse/storage"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestProxyModifyLabelsDescriptor(t *testing.T) {
	file := protocol.File_data_store_proto
	methods := file.Services().ByName("DataStore").Methods()
	for _, name := range []protoreflect.Name{"PatchUserLabels", "PatchItemLabels"} {
		require.Nil(t, methods.ByName(name))
	}
	for _, name := range []protoreflect.Name{"PatchLabelsRequest", "PatchLabelsResponse"} {
		require.Nil(t, file.Messages().ByName(name))
	}
	for _, tc := range []struct {
		name   protoreflect.Name
		labels protoreflect.FieldNumber
	}{{"UserPatch", 1}, {"ItemPatch", 4}} {
		fields := file.Messages().ByName(tc.name).Fields()
		labels := fields.ByName("labels")
		require.NotNil(t, labels)
		require.Equal(t, tc.labels, labels.Number())
		require.Equal(t, protoreflect.BytesKind, labels.Kind())
		require.Nil(t, fields.ByName("document"))
	}
	var carriers []protoreflect.Name
	for i := 0; i < methods.Len(); i++ {
		method := methods.Get(i)
		for j := 0; j < method.Input().Fields().Len(); j++ {
			msg := method.Input().Fields().Get(j).Message()
			if msg != nil && msg.Fields().ByName("merge") != nil {
				carriers = append(carriers, method.Name())
				require.Equal(t, protoreflect.BoolKind, msg.Fields().ByName("merge").Kind())
				limit := msg.Fields().ByName("max_labels_size")
				require.NotNil(t, limit)
				require.Equal(t, protoreflect.Int64Kind, limit.Kind())
			}
		}
	}
	require.ElementsMatch(t, []protoreflect.Name{"ModifyUser", "ModifyItem"}, carriers)
}

type labelsPatchTestStore struct {
	Database
	patches chan any
}

func (s labelsPatchTestStore) ModifyUser(_ context.Context, id string, patch UserPatch) error {
	s.patches <- patch
	return labelsTestError(id)
}

func (s labelsPatchTestStore) ModifyItem(_ context.Context, id string, patch ItemPatch) error {
	s.patches <- patch
	return labelsTestError(id)
}

func labelsTestError(id string) error {
	switch id {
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
	case "transport-quota":
		return status.Error(codes.ResourceExhausted, "backend quota")
	default:
		return fmt.Errorf("unexpected id: %q", id)
	}
}

func TestProxyModifyLabels(t *testing.T) {
	store := labelsPatchTestStore{patches: make(chan any, 1)}
	lis := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	protocol.RegisterDataStoreServer(server, NewProxyServer(store))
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
	comment := "edited"
	timestamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, entity := range []string{"user", "item"} {
		t.Run(entity, func(t *testing.T) {
			categories := []string{"news"}
			call := func(id string, merge bool, labels, wantLabels any) error {
				t.Helper()
				const limit = 98765
				var want any
				var err error
				switch entity {
				case "user":
					patch := UserPatch{Merge: merge, MaxLabelsSize: limit, Labels: labels, Comment: &comment}
					err = client.ModifyUser(t.Context(), id, patch)
					patch.Labels = wantLabels
					want = patch
				case "item":
					patch := ItemPatch{Merge: merge, MaxLabelsSize: limit, Labels: labels, Comment: &comment, Timestamp: &timestamp, IsHidden: new(true), Categories: categories}
					err = client.ModifyItem(t.Context(), id, patch)
					patch.Labels = wantLabels
					want = patch
				}
				select {
				case got := <-store.patches:
					require.Equal(t, want, got)
				default:
					t.Fatalf("missing %s patch: %v", entity, err)
				}
				return err
			}
			exact := json.RawMessage(`{"old":null,"id":9007199254740993}`)
			// Re-marshaling this value would HTML-escape it past gRPC's 4 MiB limit.
			large := json.RawMessage(`"` + strings.Repeat("<", 3<<20-2) + `"`)
			for _, value := range []any{large, nil, json.RawMessage(`null`), exact} {
				require.NoError(t, call("ok", true, value, value))
			}
			if entity == "item" {
				// Omission leaves categories alone; an explicit empty slice clears them.
				for _, categories = range [][]string{nil, {}} {
					require.NoError(t, call("ok", true, exact, exact))
				}
				categories = []string{"news"}
			}
			// Ordinary modifications still deliver replacement values to the backend.
			replacement := map[string]any{"name": "new"}
			require.NoError(t, call("ok", false, replacement, replacement))
			require.NoError(t, call("ok", false, json.RawMessage(`null`), nil))
			for _, tc := range []struct {
				id   string
				want error
			}{
				{"missing", storage.ErrNotFound}, {"invalid", ErrInvalidLabelsPatch}, {"large", ErrLabelsTooLarge}, {"conflict", ErrLabelsConflict},
			} {
				require.ErrorIs(t, call(tc.id, true, exact, exact), tc.want)
			}
			err := call("transport-quota", true, exact, exact)
			require.Equal(t, codes.ResourceExhausted, status.Code(err))
			require.NotErrorIs(t, err, ErrLabelsTooLarge)
			err = call("missing", false, nil, nil)
			require.Equal(t, codes.Unknown, status.Code(err))
			require.NotErrorIs(t, err, storage.ErrNotFound)
		})
	}
}
