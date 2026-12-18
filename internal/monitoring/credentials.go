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

package monitoring

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"regexp"

	corev1 "k8s.io/api/core/v1"
)

// The gateway's copy of a credential is a Secret in the monitoring
// namespace with this label, holding the token's hash, never the token
// (contract monitoring.md, section 3).
const (
	LabelCredential = "kurnik.run/monitoring-credential"
	KeySHA256       = "sha256"
	KeyTenantID     = "tenantID"
	KeyRole         = "role"
)

var (
	hexSum   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	tenantID = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?_[0-9a-f-]{36}$`)
)

// FromSecrets builds the credentials from the gateway's Secrets. A Secret
// that is not a whole, well-formed credential is skipped and reported, so
// one bad Secret takes no other tenant's access away.
func FromSecrets(secrets []*corev1.Secret) (map[string]Credential, []string) {
	m := make(map[string]Credential, len(secrets))
	var skipped []string
	for _, s := range secrets {
		sum, id, role := string(s.Data[KeySHA256]), string(s.Data[KeyTenantID]), string(s.Data[KeyRole])
		if !hexSum.MatchString(sum) || !tenantID.MatchString(id) || (role != RoleWrite && role != RoleRead) {
			skipped = append(skipped, s.Name)
			continue
		}
		if old, dup := m[sum]; dup && old != (Credential{TenantID: id, Role: role}) {
			// The same token for two tenants or roles: neither is trusted.
			m[sum] = Credential{}
			skipped = append(skipped, s.Name)
			continue
		}
		m[sum] = Credential{TenantID: id, Role: role}
	}
	for sum, cr := range m {
		if cr == (Credential{}) {
			delete(m, sum)
		}
	}
	return m, skipped
}

// NewToken returns a new random token and its hash for the gateway's copy.
func NewToken() (token, sum string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, Sum(token), nil
}

// Sum is the hex SHA-256 of a token.
func Sum(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}
