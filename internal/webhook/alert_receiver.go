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
	"errors"
	"fmt"
	"net/http"
	"reflect"

	admissionv1 "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/controller"
)

// AlertReceiver refuses an AlertReceiver to which the operator would send
// nothing: an address no alert can reach, e-mail without a mail server, and
// more than the tenant may have (decision 0047). The operator checks the same
// again, as the settings may change later and two requests at once may both
// pass the count.
type AlertReceiver struct {
	Reader client.Reader
}

// +kubebuilder:webhook:path=/validate-alert-receiver,mutating=false,failurePolicy=fail,sideEffects=None,groups=kurnik.run,resources=alertreceivers,verbs=create;update,versions=v1alpha1,name=alert-receiver.kurnik.run,admissionReviewVersions=v1

// Handle answers one admission request.
func (h AlertReceiver) Handle(ctx context.Context, req admission.Request) admission.Response {
	var a kurnikv1.AlertReceiver
	if err := json.Unmarshal(req.Object.Raw, &a); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if len(a.Annotations[controller.AnnotationTestAlert]) > controller.MaxTestAlertValue {
		return refuseReceiver(controller.ReasonTestAlertInvalid, fmt.Sprintf(
			"The annotation %s has more than %d characters. Set it to the time now.",
			controller.AnnotationTestAlert, controller.MaxTestAlertValue))
	}
	if req.Operation == admissionv1.Update {
		var old kurnikv1.AlertReceiver
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, err)
		}
		// Labels and finalizers can change also when the settings no longer
		// let the receiver be made.
		if reflect.DeepEqual(old.Spec, a.Spec) {
			return admission.Allowed("")
		}
	}
	settings, err := controller.AlertingSettings(ctx, h.Reader)
	if err != nil && !errors.Is(err, controller.ErrAlertingSettings) {
		return admission.Errored(http.StatusInternalServerError, err)
	}
	if err != nil {
		logf.FromContext(ctx).Error(err, "the settings for alerts")
		return refuseReceiver(controller.ReasonSettingsInvalid, controller.SettingsInvalid)
	}
	if reason, message := controller.AlertReceiverRefusal(&a.Spec, settings); reason != "" {
		return refuseReceiver(reason, message)
	}
	if req.Operation == admissionv1.Create {
		var list kurnikv1.AlertReceiverList
		if err := h.Reader.List(ctx, &list, client.InNamespace(req.Namespace)); err != nil {
			return admission.Errored(http.StatusInternalServerError, err)
		}
		if len(list.Items) >= controller.MaxAlertReceivers {
			return refuseReceiver(controller.ReasonTooManyAlertReceivers, controller.TooManyAlertReceivers)
		}
	}
	return admission.Allowed("")
}

func refuseReceiver(reason, message string) admission.Response {
	return admission.Denied(fmt.Sprintf("[%s] %s", reason, message))
}
