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

// Package kurnik carries the manifests the installer applies: the operator's
// kustomize tree, the cluster classes and their add-on sets.
package kurnik

import "embed"

// Manifests holds config/, classes/ and addons/ as they are in the repository.
//
//go:embed all:config classes addons
var Manifests embed.FS
