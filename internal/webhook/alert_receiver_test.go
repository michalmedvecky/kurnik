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

package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
	"github.com/michalmedvecky/kurnik/internal/monitoring"
)

func TestAlertReceiver(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = kurnikv1.AddToScheme(scheme)
	receiver := func(name string, spec kurnikv1.AlertReceiverSpec) *kurnikv1.AlertReceiver {
		return &kurnikv1.AlertReceiver{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-team-a", Name: name}, Spec: spec}
	}
	mail := kurnikv1.AlertReceiverSpec{Email: &kurnikv1.EmailReceiver{To: []kurnikv1.EmailAddress{"ops@example.com"}}}
	hook := func(url string) kurnikv1.AlertReceiverSpec {
		return kurnikv1.AlertReceiverSpec{Webhook: &kurnikv1.WebhookReceiver{URL: url, Format: kurnikv1.WebhookJSON}}
	}
	settings := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: controller.SystemNamespace, Name: controller.AlertingSecret},
		Data: map[string][]byte{monitoring.KeySMTPHost: []byte("mail.example.com:25"), monitoring.KeySMTPFrom: []byte("k@example.com")}}
	badSettings := settings.DeepCopy()
	badSettings.Data[monitoring.KeySMTPHost] = []byte("smtp://k:secret@mail.example.com:25")
	full := make([]client.Object, 0, controller.MaxAlertReceivers)
	for i := range controller.MaxAlertReceivers {
		full = append(full, receiver(fmt.Sprintf("r%d", i), mail))
	}
	const public = "https://hooks.example.com/secret"
	for _, tc := range []struct {
		name string
		objs []client.Object
		spec kurnikv1.AlertReceiverSpec
		old  *kurnikv1.AlertReceiverSpec
		want string
	}{
		{"mail", []client.Object{settings}, mail, nil, ""},
		{"mail without a server", nil, mail, nil, "[MailServerMissing]"},
		{"settings with a mistake", []client.Object{badSettings}, hook(public), nil, "[AlertingSettingsInvalid]"},
		{"webhook", nil, hook(public), nil, ""},
		{"private webhook", nil, hook("https://192.168.1.1/secret"), nil, "[WebhookAddressNotAllowed]"},
		{"changed to a private webhook", nil, hook("https://[::1]/secret"), new(hook(public)), "[WebhookAddressNotAllowed]"},
		{"one more than allowed", full, hook(public), nil, "[TooManyAlertReceivers]"},
		{"change of one of the most allowed", full, hook(public), new(mail), ""},
		{"test asked for", nil, mail, new(mail), ""},
		{"test asked for with a long value", nil, mail, new(mail), "[TestAlertInvalid]"},
		{"labels, after the mail server went", nil, mail, new(mail), ""},
	} {
		req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: admissionv1.Create, Namespace: "tenant-team-a"}}
		object := receiver("new", tc.spec)
		switch tc.name {
		case "test asked for":
			object.Annotations = map[string]string{controller.AnnotationTestAlert: "2026-12-28T12:00:00Z"}
		case "test asked for with a long value":
			object.Annotations = map[string]string{controller.AnnotationTestAlert: strings.Repeat("1", 65)}
		}
		req.Object.Raw, _ = json.Marshal(object)
		if tc.old != nil {
			req.Operation = admissionv1.Update
			req.OldObject.Raw, _ = json.Marshal(receiver("new", *tc.old))
		}
		h := AlertReceiver{Reader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objs...).Build()}
		resp := h.Handle(context.Background(), req)
		msg := ""
		if resp.Result != nil {
			msg = resp.Result.Message
		}
		if resp.Allowed != (tc.want == "") || !strings.HasPrefix(msg, tc.want) || strings.Contains(msg, "secret") {
			t.Errorf("%s: allowed %v, %q; want %q", tc.name, resp.Allowed, msg, tc.want)
		}
	}
}
