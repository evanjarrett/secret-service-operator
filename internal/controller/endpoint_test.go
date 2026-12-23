/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"slices"
	"strings"
	"testing"
)

func TestParseEndpoint(t *testing.T) {
	valid := map[string]struct {
		addresses []string
		port      int32
	}{
		"192.0.2.1:80":              {[]string{"192.0.2.1"}, 80},
		"192.0.2.1,192.0.2.2:8043":  {[]string{"192.0.2.1", "192.0.2.2"}, 8043},
		"192.0.2.1, 192.0.2.2:80\n": {[]string{"192.0.2.1", "192.0.2.2"}, 80},
		"192.0.2.1,192.0.2.1:80":    {[]string{"192.0.2.1"}, 80},
	}
	for value, want := range valid {
		got, err := parseEndpoint(value)
		if err != nil {
			t.Errorf("parseEndpoint(%q): %v", value, err)
		} else if !slices.Equal(got.addresses, want.addresses) || got.port != want.port {
			t.Errorf("parseEndpoint(%q) = %+v, want %+v", value, got, want)
		}
	}

	for _, value := range []string{
		"", "192.0.2.1", ":80", "192.0.2.1:", "192.0.2.1:0", "192.0.2.1:65536", "192.0.2.1:http",
		"192.0.2.1,:80", "192.0.2.1,192.0.2.999:80", "192.0.2.1:80,192.0.2.2:80", "80:192.0.2.1",
		"[2001:db8::1]:80", "example.com:80", "127.0.0.1:80", "169.254.1.1:80", "0.0.0.0:80",
	} {
		_, err := parseEndpoint(value)
		if err == nil {
			t.Errorf("parseEndpoint(%q) succeeded, want an error", value)
			continue
		}
		for _, secret := range []string{"192.0", "2001", "example", "127.0", "169.254", "0.0.0"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("parseEndpoint(%q) error leaks the value: %v", value, err)
			}
		}
	}
}
