// Copyright 2025 gorse Project Authors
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

package logics

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gorse-io/gorse/config"
	"github.com/samber/lo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"modernc.org/quickjs"
)

const fetchTimeout = 30 * time.Second

var (
	fetchHeaderName    = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	fetchHeaderControl = regexp.MustCompile(`[\x00-\x08\x0a-\x1f\x7f]`)
)

type External struct {
	vm     *quickjs.VM
	client *http.Client
	script string
	name   string
}

func NewExternal(cfg config.ExternalConfig) (*External, error) {
	vm, err := quickjs.NewVM()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "external script setup failed: %v", err)
	}

	// Register fetch function
	external := &External{
		vm:     vm,
		client: &http.Client{Timeout: fetchTimeout},
		script: cfg.Script,
		name:   cfg.Name,
	}
	if err = vm.RegisterFunc("fetch", external.fetch, false); err != nil {
		return nil, status.Errorf(codes.Internal, "external script setup failed: %v", err)
	}

	return external, nil
}

func (e *External) Close() error {
	return e.vm.Close()
}

func (e *External) Pull(userId string) (res []string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if cause, ok := r.(error); ok && status.Code(cause) != codes.Unknown {
				err = cause
			} else {
				err = status.Errorf(codes.Internal, "external script failed: %v", r)
			}
		}
	}()

	userIdKey, err := e.vm.NewAtom("user_id")
	if err != nil {
		return nil, status.Errorf(codes.Internal, "external script setup failed: %v", err)
	}
	err = e.vm.GlobalObject().SetProperty(userIdKey, userId)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "external script setup failed: %v", err)
	}
	result, err := e.vm.Eval(e.script, quickjs.EvalGlobal)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "external script evaluation failed")
	}
	var raw string
	switch v := result.(type) {
	case string:
		raw = v
	case *quickjs.Object:
		raw = v.String()
	default:
		return nil, status.Error(codes.InvalidArgument, "script must return string or object")
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, status.Error(codes.InvalidArgument, "script must return a JSON array of item IDs")
	}
	return items, nil
}

func (e *External) fetch(args ...quickjs.Value) quickjs.Value {
	var (
		url string
		req = quickjs.UndefinedValue
	)
	if len(args) == 1 {
		switch v := lo.Must(args[0].Any()).(type) {
		case string:
			url = v
		case *quickjs.Object:
			req = args[0]
		default:
			panic(status.Error(codes.InvalidArgument, "fetch requires first argument to be string or object"))
		}
	} else if len(args) == 2 {
		if _, ok := lo.Must(args[0].Any()).(string); !ok {
			panic(status.Error(codes.InvalidArgument, "fetch requires first argument to be string"))
		}
		if _, ok := lo.Must(args[1].Any()).(*quickjs.Object); !ok {
			panic(status.Error(codes.InvalidArgument, "fetch requires second argument to be object"))
		}
		url = lo.Must(args[0].Any()).(string)
		req = args[1]
	} else {
		panic(status.Error(codes.InvalidArgument, "fetch requires 1 or 2 arguments"))
	}
	r := e.parseRequest(url, req)
	resp, err := e.client.Do(r)
	if err != nil {
		panic(status.Errorf(codes.Unavailable, "external fetch failed: %v", err))
	}
	defer resp.Body.Close()
	return e.newResponse(resp)
}

// parseRequest parse Fetch API Request.
func (e *External) parseRequest(url string, req quickjs.Value) *http.Request {
	method := "GET"
	var headers map[string]any
	body := ""
	if !req.IsUndefined() {
		stringOption := func(name, fallback string) string {
			value := lo.Must(req.GetPropertyValue(lo.Must(e.vm.NewAtom(name))))
			if value.IsUndefined() {
				return fallback
			}
			s, ok := lo.Must(value.Any()).(string)
			if !ok {
				panic(status.Errorf(codes.InvalidArgument, "fetch %s must be a string", name))
			}
			return s
		}
		method = stringOption("method", method)
		// Request.headers
		headersKey := lo.Must(e.vm.NewAtom("headers"))
		headersValue := lo.Must(req.GetPropertyValue(headersKey))
		if !headersValue.IsUndefined() {
			headersObj, ok := lo.Must(headersValue.Any()).(*quickjs.Object)
			if !ok || json.Unmarshal([]byte(headersObj.String()), &headers) != nil || headers == nil {
				panic(status.Error(codes.InvalidArgument, "invalid fetch headers"))
			}
		}
		url = stringOption("url", url)
		body = stringOption("body", body)
	}

	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil || method == "" || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.Hostname() == "" {
		panic(status.Error(codes.InvalidArgument, "invalid fetch request"))
	}
	for key, raw := range headers {
		value, ok := raw.(string)
		if !ok || !fetchHeaderName.MatchString(key) || fetchHeaderControl.MatchString(value) {
			panic(status.Error(codes.InvalidArgument, "invalid fetch headers"))
		}
		r.Header.Add(key, value)
	}
	return r
}

// newResponse convert http.Response to Fetch API Response.
func (e *External) newResponse(resp *http.Response) quickjs.Value {
	if resp == nil {
		return quickjs.UndefinedValue
	}
	response := lo.Must(e.vm.NewObjectValue())
	// Response.ok
	okKey := lo.Must(e.vm.NewAtom("ok"))
	lo.Must0(response.SetProperty(okKey, resp.StatusCode >= 200 && resp.StatusCode < 300))
	// Response.status
	statusKey := lo.Must(e.vm.NewAtom("status"))
	lo.Must0(response.SetProperty(statusKey, resp.StatusCode))
	// Response.statusText
	statusTextKey := lo.Must(e.vm.NewAtom("statusText"))
	lo.Must0(response.SetProperty(statusTextKey, resp.Status))
	// Response.body
	bodyKey := lo.Must(e.vm.NewAtom("body"))
	body := lo.Must(io.ReadAll(resp.Body))
	lo.Must0(response.SetProperty(bodyKey, string(body)))
	// Response.headers
	headersKey := lo.Must(e.vm.NewAtom("headers"))
	headers := lo.Must(e.vm.NewObjectValue())
	for key, values := range resp.Header {
		headerKey := lo.Must(e.vm.NewAtom(key))
		lo.Must0(headers.SetProperty(headerKey, strings.Join(values, ", ")))
	}
	lo.Must0(response.SetProperty(headersKey, headers))
	return response
}
