//go:build linux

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

package main

import "syscall"

// Magic numbers of network file systems (statfs(2)), and of FUSE, which
// carries sshfs and S3 mounts.
var networkFSTypes = map[int64]bool{
	0x6969:     true, // NFS
	0xFF534D42: true, // CIFS
	0xFE534D42: true, // SMB2
	0x517B:     true, // SMB
	0x65735546: true, // FUSE
	0x00C36400: true, // Ceph
}

// isNetworkFS tells whether path is on a network file system.
func isNetworkFS(path string) (bool, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false, err
	}
	return networkFSTypes[int64(st.Type)], nil //nolint:unconvert // Type is int32 on some architectures
}
