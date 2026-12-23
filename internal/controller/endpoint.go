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
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
)

// endpointValue is a parsed secret value: one or more IPv4 addresses sharing a port.
type endpointValue struct {
	addresses []string
	port      int32
}

// parseEndpoint parses "ip:port" or "ip1,ip2:port".
//
// The values come from a Secret and the errors are logged, so errors must never
// include any part of the input.
func parseEndpoint(value string) (endpointValue, error) {
	hosts, portStr, found := strings.Cut(strings.TrimSpace(value), ":")
	if !found || strings.Contains(portStr, ":") {
		return endpointValue{}, errors.New("expected format ip:port or ip1,ip2:port")
	}

	port, err := strconv.ParseInt(portStr, 10, 32)
	if err != nil || port < 1 || port > 65535 {
		return endpointValue{}, errors.New("port must be a number from 1 to 65535")
	}

	var addresses []string
	for host := range strings.SplitSeq(hosts, ",") {
		ip := net.ParseIP(strings.TrimSpace(host))
		if ip == nil {
			return endpointValue{}, errors.New("contains an invalid IP address")
		}
		// The API server rejects these in EndpointSlices, with an error that
		// quotes the address.
		if ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return endpointValue{}, errors.New("contains an unspecified, loopback or link-local IP address")
		}
		if address := ip.String(); !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}

	return endpointValue{addresses: addresses, port: int32(port)}, nil
}
