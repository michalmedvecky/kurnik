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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AlertSeverity is how serious an alert is.
// +kubebuilder:validation:Enum=warning;critical
type AlertSeverity string

// The severities of kurnik's alerts.
const (
	AlertWarning  AlertSeverity = "warning"
	AlertCritical AlertSeverity = "critical"
)

// WebhookFormat is what kurnik sends to a webhook.
// +kubebuilder:validation:Enum=slack;json
type WebhookFormat string

// The formats of a webhook's messages.
const (
	WebhookSlack WebhookFormat = "slack"
	WebhookJSON  WebhookFormat = "json"
)

// EmailAddress is one plain address, without a name.
// +kubebuilder:validation:MaxLength=254
// +kubebuilder:validation:XValidation:rule=`self.matches(r'^[A-Za-z0-9_][A-Za-z0-9_%+-]*(\.[A-Za-z0-9_%+-]+)*@[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$')`,message="give plain e-mail addresses, such as ops@example.com"
type EmailAddress string

// EmailReceiver gets alerts by e-mail, through the installation's mail server.
type EmailReceiver struct {
	// to is who gets the mail; one mail goes to all of them.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=10
	// +listType=set
	To []EmailAddress `json:"to"`
}

// WebhookReceiver gets alerts over https.
type WebhookReceiver struct {
	// url is where the alerts are posted. It is often a password: everyone who
	// may read this object can use it. It must be on the internet, or in a
	// network that the platform's administrator allows.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule=`self.matches(r'^https://[^\s{}\\]+$')`,message="give the whole address of the webhook, starting with https://"
	URL string `json:"url"`
	// format is slack for Slack and what takes its messages, such as Mattermost
	// and Rocket.Chat, and json for Alertmanager's own webhook format.
	Format WebhookFormat `json:"format"`
}

// AlertReceiverSpec says where alerts are sent, and which.
// +kubebuilder:validation:XValidation:rule="has(self.email) != has(self.webhook)",message="set either email or webhook"
type AlertReceiverSpec struct {
	// minSeverity is critical for critical alerts only.
	// +optional
	// +kubebuilder:default=warning
	MinSeverity AlertSeverity `json:"minSeverity,omitempty"`
	// +optional
	Email *EmailReceiver `json:"email,omitempty"`
	// +optional
	Webhook *WebhookReceiver `json:"webhook,omitempty"`
}

// AlertReceiverStatus is what the operator made of it.
type AlertReceiverStatus struct {
	// conditions: Ready says that alerts are sent to the receiver, or why not.
	// TestDelivered says what became of the last test alert.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// usedGeneration is the generation of the object with which alerts are sent
	// now, also while Ready says why a change cannot take effect. 0 is none.
	// +optional
	UsedGeneration int64 `json:"usedGeneration,omitempty"`
	// lastTest is the value of the annotation kurnik.run/test-alert with which
	// the last test alert was asked for; TestDelivered is about that one.
	// +optional
	LastTest string `json:"lastTest,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.spec.minSeverity`
// +kubebuilder:printcolumn:name="Email",type=string,JSONPath=`.spec.email.to`
// +kubebuilder:printcolumn:name="Format",type=string,JSONPath=`.spec.webhook.format`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Tested",type=string,JSONPath=`.status.conditions[?(@.type=="TestDelivered")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AlertReceiver is one place to which the alerts of a tenant's clusters are
// sent (decision 0047). It lives in the tenant's namespace, and the tenant's
// owners make it.
type AlertReceiver struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AlertReceiverSpec   `json:"spec"`
	Status AlertReceiverStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AlertReceiverList contains a list of AlertReceiver.
type AlertReceiverList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AlertReceiver `json:"items"`
}

func init() {
	knownTypes = append(knownTypes, &AlertReceiver{}, &AlertReceiverList{})
}
