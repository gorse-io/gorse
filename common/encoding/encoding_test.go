// Copyright 2022 gorse Project Authors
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

package encoding

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
)

type eofWithDataReader struct {
	data []byte
	done bool
}

func (r *eofWithDataReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		r.done = true
		return n, io.EOF
	}
	return n, nil
}

func TestReadWriteSlice(t *testing.T) {
	a := []float32{1, 2, 3, 4}
	buf := bytes.NewBuffer(nil)
	err := WriteSlice(buf, a)
	assert.NoError(t, err)
	var b []float32
	err = ReadSlice(buf, &b)
	assert.NoError(t, err)
	assert.Equal(t, a, b)
}

func TestWriteString(t *testing.T) {
	a := "abc"
	buf := bytes.NewBuffer(nil)
	err := WriteString(buf, a)
	assert.NoError(t, err)
	var b string
	b, err = ReadString(buf)
	assert.NoError(t, err)
	assert.Equal(t, a, b)
}

func TestWriteGob(t *testing.T) {
	a := "abc"
	buf := bytes.NewBuffer(nil)
	err := WriteGob(buf, a)
	assert.NoError(t, err)
	var b string
	err = ReadGob(buf, &b)
	assert.NoError(t, err)
	assert.Equal(t, a, b)
}

func TestReadWriteEmptyStringAndBytes(t *testing.T) {
	buf := bytes.NewBuffer(nil)
	err := WriteString(buf, "")
	assert.NoError(t, err)
	got, err := ReadString(bytes.NewReader(buf.Bytes()))
	assert.NoError(t, err)
	assert.Equal(t, "", got)

	buf.Reset()
	err = WriteBytes(buf, []byte{})
	assert.NoError(t, err)
	gotBytes, err := ReadBytes(bytes.NewReader(buf.Bytes()))
	assert.NoError(t, err)
	assert.Empty(t, gotBytes)
}

func TestReadBytesFinalChunkWithEOF(t *testing.T) {
	buf := bytes.NewBuffer(nil)
	err := WriteBytes(buf, []byte("hello"))
	assert.NoError(t, err)
	header := bytes.NewReader(buf.Bytes()[:4])
	payload := &eofWithDataReader{data: buf.Bytes()[4:]}
	got, err := ReadBytes(io.MultiReader(header, payload))
	assert.NoError(t, err)
	assert.Equal(t, []byte("hello"), got)
}

func TestReadNegativeLength(t *testing.T) {
	buf := bytes.NewBuffer(nil)
	assert.NoError(t, binary.Write(buf, binary.LittleEndian, int32(-1)))
	_, err := ReadBytes(buf)
	assert.Error(t, err)

	buf.Reset()
	assert.NoError(t, binary.Write(buf, binary.LittleEndian, int32(-5)))
	var s []float32
	err = ReadSlice(buf, &s)
	assert.Error(t, err)
}
