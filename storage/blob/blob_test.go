// Copyright 2024 gorse Project Authors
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

package blob

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorse-io/gorse/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBlob(t *testing.T) {
	// start server
	lis, err := net.Listen("tcp", "localhost:0")
	assert.NoError(t, err)
	grpcServer := grpc.NewServer()
	protocol.RegisterBlobStoreServer(grpcServer, NewMasterStoreServer(path.Join(t.TempDir(), "blob")))
	go func() {
		err = grpcServer.Serve(lis)
		assert.NoError(t, err)
	}()
	defer grpcServer.Stop()

	// create client
	clientConn, err := grpc.NewClient("passthrough:///"+lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	assert.NoError(t, err)
	client := NewMasterStoreClient(clientConn)

	// write a temp file
	w, done, err := client.Create("test")
	assert.NoError(t, err)
	_, err = w.Write([]byte("hello world"))
	assert.NoError(t, err)
	assert.NoError(t, w.Close())
	<-done

	// read the file
	r, err := client.Open("test")
	assert.NoError(t, err)
	content := make([]byte, 11)
	_, err = r.Read(content)
	assert.NoError(t, err)
	assert.Equal(t, "hello world", string(content))
	_, err = r.Read(content)
	assert.ErrorIs(t, err, io.EOF)

	// list files
	files, err := client.List()
	assert.NoError(t, err)
	assert.Contains(t, files, "test")

	// remove the file
	err = client.Remove("test")
	assert.NoError(t, err)
	files, err = client.List()
	assert.NoError(t, err)
	assert.NotContains(t, files, "test")
}

func TestBlobMultiChunkUpload(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "blob")
	lis, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	grpcServer := grpc.NewServer()
	protocol.RegisterBlobStoreServer(grpcServer, NewMasterStoreServer(dir))
	go func() {
		_ = grpcServer.Serve(lis)
	}()
	defer grpcServer.Stop()

	clientConn, err := grpc.NewClient("passthrough:///"+lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = clientConn.Close() }()
	client := NewMasterStoreClient(clientConn)

	// Multiple writes separated in time must share one upload timestamp instead of failing with "inconsistent timestamp".
	w, done, err := client.Create("multi")
	require.NoError(t, err)
	first := bytes.Repeat([]byte("a"), 1024)
	second := bytes.Repeat([]byte("b"), 1024)
	_, err = w.Write(first)
	require.NoError(t, err)
	time.Sleep(15 * time.Millisecond)
	_, err = w.Write(second)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	<-done

	r, err := client.Open("multi")
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	assert.Equal(t, append(first, second...), got)

	// Empty 0-byte upload must still create the target blob cleanly.
	wEmpty, doneEmpty, err := client.Create("empty")
	require.NoError(t, err)
	require.NoError(t, wEmpty.Close())
	<-doneEmpty

	rEmpty, err := client.Open("empty")
	require.NoError(t, err)
	emptyGot, err := io.ReadAll(rEmpty)
	require.NoError(t, err)
	require.NoError(t, rEmpty.Close())
	assert.Empty(t, emptyGot)

	files, err := client.List()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"multi", "empty"}, files)
}

func TestBlobUploadErrorCleanupAndNoDeadlock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "blob")
	lis, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	var handlerWG sync.WaitGroup
	var trackBroken atomic.Bool
	brokenStarted := make(chan struct{})
	var brokenOnce sync.Once
	grpcServer := grpc.NewServer(grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		handlerWG.Add(1)
		defer handlerWG.Done()
		if trackBroken.Load() {
			brokenOnce.Do(func() { close(brokenStarted) })
		}
		return handler(srv, ss)
	}))
	protocol.RegisterBlobStoreServer(grpcServer, NewMasterStoreServer(dir))
	go func() {
		_ = grpcServer.Serve(lis)
	}()
	defer func() {
		grpcServer.Stop()
		handlerWG.Wait()
	}()

	clientConn, err := grpc.NewClient("passthrough:///"+lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = clientConn.Close() }()
	rawClient := protocol.NewBlobStoreClient(clientConn)

	// Server error mid-upload must remove the temporary upload-* file instead of leaking it.
	stream, err := rawClient.UploadBlob(context.Background())
	require.NoError(t, err)
	ts := timestamppb.Now()
	require.NoError(t, stream.Send(&protocol.UploadBlobRequest{Name: "a", Timestamp: ts, Data: []byte("part1")}))
	_ = stream.Send(&protocol.UploadBlobRequest{Name: "b", Timestamp: ts, Data: []byte("part2")})
	_, err = stream.CloseAndRecv()
	require.Error(t, err)

	// Empty-name upload must be rejected and leave no temp file behind.
	emptyStream, err := rawClient.UploadBlob(context.Background())
	require.NoError(t, err)
	_ = emptyStream.Send(&protocol.UploadBlobRequest{Name: "", Timestamp: ts, Data: []byte("part1")})
	_, err = emptyStream.CloseAndRecv()
	require.Error(t, err)

	client := NewMasterStoreClient(clientConn)
	files, err := client.List()
	require.NoError(t, err)
	for _, f := range files {
		assert.False(t, strings.HasPrefix(f, "upload-"), "orphaned temp file leaked: %s", f)
	}

	// Client write must not deadlock when the gRPC transport fails mid-upload, and must surface a non-EOF error.
	trackBroken.Store(true)
	w, done, err := client.Create("broken")
	require.NoError(t, err)
	_, err = w.Write([]byte("init"))
	require.NoError(t, err)
	select {
	case <-brokenStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("server did not start UploadBlob stream")
	}
	grpcServer.Stop()

	writeDone := make(chan error, 1)
	go func() {
		chunk := bytes.Repeat([]byte("x"), 64*1024)
		var writeErr error
		for range 200 {
			if _, writeErr = w.Write(chunk); writeErr != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = w.Close()
		writeDone <- writeErr
	}()

	select {
	case writeErr := <-writeDone:
		require.Error(t, writeErr)
		assert.NotErrorIs(t, writeErr, io.EOF)
	case <-time.After(3 * time.Second):
		t.Fatal("writer deadlocked after gRPC send error")
	}
	<-done
	handlerWG.Wait()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasPrefix(entry.Name(), "upload-"), "orphaned temp file leaked after abort: %s", entry.Name())
	}
}
