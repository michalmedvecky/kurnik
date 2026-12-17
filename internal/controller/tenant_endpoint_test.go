/*
Copyright 2026 The kurnik authors.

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
	"context"
	"net"
	"slices"
	"testing"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

type fakeResolver map[string][]net.IP

func (f fakeResolver) LookupIP(_ context.Context, _, host string) ([]net.IP, error) {
	if ips, ok := f[host]; ok {
		return ips, nil
	}
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func TestEndpointAddresses(t *testing.T) {
	r := fakeResolver{"pve.example.com": {net.ParseIP("192.0.2.10"), net.ParseIP("2001:db8::10")}}
	addrs, err := endpointAddresses(context.Background(), r,
		[]string{"https://pve.example.com/", "https://192.0.2.11:8006", "https://pve.example.com:8443/api2/json", "http://pve.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"192.0.2.10/32", "2001:db8::10/128", "192.0.2.11/32"}; !slices.Equal(addrs, want) {
		t.Errorf("addresses = %v, want %v", addrs, want)
	}
	if _, err := endpointAddresses(context.Background(), r, []string{"https://unknown.example.com"}); err == nil {
		t.Error("an endpoint that does not resolve is accepted")
	}
}

func TestHostRules(t *testing.T) {
	got := hostRules([]kurnikv1.HostAccess{{Protocol: "udp", Ports: []int32{53, 123}}, {Protocol: "icmp"}, {Protocol: "icmpv6"}})
	want := []proxmox.HostRule{{Proto: "udp", Dport: "53,123"}, {Proto: "icmp"}, {Proto: "ipv6-icmp"}}
	if !slices.Equal(got, want) {
		t.Errorf("hostRules = %+v, want %+v", got, want)
	}
}

func TestDNSOnHosts(t *testing.T) {
	hosts := []string{"192.0.2.1/32", "2001:db8::1/128", "fe80::/10"}
	dns := []string{"192.0.2.1", "198.51.100.53", "2001:db8::1"}
	if got := dnsOnHosts(dns, hosts, nil); !slices.Equal(got, []string{"192.0.2.1", "2001:db8::1"}) {
		t.Errorf("dnsOnHosts = %v", got)
	}
	open := []kurnikv1.HostAccess{{Protocol: "udp", Ports: []int32{53}}}
	if got := dnsOnHosts(dns, hosts, open); got != nil {
		t.Errorf("dnsOnHosts with udp 53 allowed = %v", got)
	}
	if got := dnsOnHosts(dns, hosts, []kurnikv1.HostAccess{{Protocol: "tcp", Ports: []int32{53}}}); len(got) != 2 {
		t.Errorf("dnsOnHosts with only tcp 53 = %v", got)
	}
}
