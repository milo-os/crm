// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:defaulter-gen=true

// CRMOperator is the configuration for the crm operator.
type CRMOperator struct {
	metav1.TypeMeta

	MetricsServer MetricsServerConfig `json:"metricsServer"`

	// WebhookServer configures the admission webhook server. When unset, the
	// manager runs without an admission webhook server and no serving cert
	// is required.
	WebhookServer *WebhookServerConfig `json:"webhookServer,omitempty"`

	// KubeconfigPath is the path to the kubeconfig file pointing at the Milo
	// control plane API server where resources are stored. When empty, the
	// controller falls back to in-cluster config / $KUBECONFIG via
	// ctrl.GetConfig(), which is useful for local development.
	KubeconfigPath string `json:"kubeconfigPath,omitempty"`

	// Onboarding configures the onboarding controllers.
	Onboarding OnboardingConfig `json:"onboarding"`
}

// OnboardingConfig configures how CRM sends invitations and grants customers
// access.
type OnboardingConfig struct {
	// InvitationTTL is how long a sent invitation can be redeemed. Defaults
	// to seven days; end-to-end tests set it to seconds.
	InvitationTTL metav1.Duration `json:"invitationTTL"`

	// AccessNamespace is the Milo namespace CRM keeps customers'
	// PolicyBindings in, next to its roles. Defaults to milo-system.
	AccessNamespace string `json:"accessNamespace"`

	// CustomerRole is the role CRM binds a redeemer to, on their
	// submission only. It lives in AccessNamespace. Defaults to
	// crm.miloapis.com-onboarding-customer, which config/components/iam
	// installs.
	CustomerRole string `json:"customerRole"`

	// EmailNamespace is the Milo namespace CRM creates invitation Emails
	// in. Defaults to milo-system.
	EmailNamespace string `json:"emailNamespace"`

	// InvitationEmailTemplate is the EmailTemplate invitations are sent with.
	// Defaults to
	// emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate,
	// the name datum-cloud/email-templates releases it under;
	// config/components/email-templates installs a copy for development.
	InvitationEmailTemplate string `json:"invitationEmailTemplate"`

	// OnboardingURL is the cloud portal page the invitation links to; the
	// submission's name is appended. Defaults to
	// https://cloud.datum.net/onboarding.
	OnboardingURL string `json:"onboardingURL"`

	// OwnerRole is the Milo role that makes the customer who completes an
	// onboarding the organization's first administrator. It must be the
	// role Milo is configured with as the organization owner role. Defaults
	// to owner.
	OwnerRole string `json:"ownerRole"`

	// OwnerRoleNamespace is the namespace of OwnerRole. Defaults to
	// datum-cloud.
	OwnerRoleNamespace string `json:"ownerRoleNamespace"`

	// CompletionEmailTemplate is the EmailTemplate that tells the
	// Opportunity owner an onboarding completed. Defaults to
	// emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate,
	// the name datum-cloud/email-templates releases it under;
	// config/components/email-templates installs a copy for development.
	CompletionEmailTemplate string `json:"completionEmailTemplate"`

	// StaffPortalURL is the base URL of the staff portal. The completion
	// email links the Opportunity owner to the customer's organization there,
	// at <StaffPortalURL>/customers/organizations/<organization>. Defaults to
	// production, https://staff.datum.net; other environments patch it, such
	// as staging's https://staff.staging.env.datum.net.
	StaffPortalURL string `json:"staffPortalURL"`

	// WriteBillingAtPlatformRoot sends the BillingAccount and BillingArrangement
	// writes to the platform root instead of the new organization's control
	// plane. Milo charges a BillingAccount's quota to the organization the
	// request is made in, so leave it false against Milo. The development
	// overlay sets it: its kind cluster is a plain Kubernetes API server, which
	// serves no organization control planes.
	WriteBillingAtPlatformRoot bool `json:"writeBillingAtPlatformRoot,omitempty"`
}

// SetDefaults_OnboardingConfig sets the invitation TTL, namespaces, email
// template, and onboarding URL.
func SetDefaults_OnboardingConfig(obj *OnboardingConfig) {
	if obj.InvitationTTL.Duration == 0 {
		obj.InvitationTTL = metav1.Duration{Duration: 7 * 24 * time.Hour}
	}
	if obj.AccessNamespace == "" {
		obj.AccessNamespace = "milo-system"
	}
	if obj.CustomerRole == "" {
		obj.CustomerRole = "crm.miloapis.com-onboarding-customer"
	}
	if obj.EmailNamespace == "" {
		obj.EmailNamespace = "milo-system"
	}
	if obj.InvitationEmailTemplate == "" {
		obj.InvitationEmailTemplate = "emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate"
	}
	if obj.OnboardingURL == "" {
		obj.OnboardingURL = "https://cloud.datum.net/onboarding"
	}
	if obj.OwnerRole == "" {
		obj.OwnerRole = "owner"
	}
	if obj.OwnerRoleNamespace == "" {
		obj.OwnerRoleNamespace = "datum-cloud"
	}
	if obj.CompletionEmailTemplate == "" {
		obj.CompletionEmailTemplate = "emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate"
	}
	if obj.StaffPortalURL == "" {
		obj.StaffPortalURL = "https://staff.datum.net"
	}
}

// RestConfig returns the *rest.Config used to connect to the Milo control plane.
// When KubeconfigPath is empty it falls back to the standard
// controller-runtime config resolution (in-cluster / $KUBECONFIG).
func (c *CRMOperator) RestConfig() (*rest.Config, error) {
	if c.KubeconfigPath == "" {
		return ctrl.GetConfig()
	}
	return clientcmd.BuildConfigFromFlags("", c.KubeconfigPath)
}

// +k8s:deepcopy-gen=true

// WebhookServerConfig configures the admission webhook server.
type WebhookServerConfig struct {
	// Host is the address that the server will listen on.
	// Defaults to "" - all addresses.
	Host string `json:"host"`

	// Port is the port number that the server will serve.
	// It will be defaulted to 9443 if unspecified.
	Port int `json:"port"`

	// TLS is the TLS configuration for the webhook server.
	TLS TLSConfig `json:"tls"`

	// ClientCAName is the CA certificate name which server used to verify remote(client)'s certificate.
	ClientCAName string `json:"clientCAName"`
}

func SetDefaults_WebhookServerConfig(obj *WebhookServerConfig) {
	if obj.TLS.CertDir == "" {
		obj.TLS.CertDir = filepath.Join(os.TempDir(), "k8s-webhook-server", "serving-certs")
	}
}

func (c *WebhookServerConfig) Options(ctx context.Context, secretsClient client.Client) webhook.Options {
	opts := webhook.Options{
		Host:     c.Host,
		Port:     c.Port,
		CertDir:  c.TLS.CertDir,
		CertName: c.TLS.CertName,
		KeyName:  c.TLS.KeyName,
	}

	if secretRef := c.TLS.SecretRef; secretRef != nil {
		opts.TLSOpts = c.TLS.Options(ctx, secretsClient)
	}

	return opts
}

// +k8s:deepcopy-gen=true

// MetricsServerConfig configures the metrics server.
type MetricsServerConfig struct {
	// SecureServing enables serving metrics via https.
	SecureServing *bool `json:"secureServing,omitempty"`

	// BindAddress is the bind address for the metrics server.
	BindAddress string `json:"bindAddress"`

	// TLS is the TLS configuration for the metrics server.
	TLS TLSConfig `json:"tls"`
}

func SetDefaults_MetricsServerConfig(obj *MetricsServerConfig) {
	if obj.SecureServing == nil {
		obj.SecureServing = ptr.To(true)
	}

	if obj.BindAddress == "" {
		obj.BindAddress = ":8443"
	}

	if len(obj.TLS.CertDir) == 0 {
		obj.TLS.CertDir = filepath.Join(os.TempDir(), "k8s-metrics-server", "serving-certs")
	}
}

func (c *MetricsServerConfig) Options(ctx context.Context, secretsClient client.Client) metricsserver.Options {
	secureServing := c.SecureServing != nil && *c.SecureServing

	opts := metricsserver.Options{
		SecureServing: secureServing,
		BindAddress:   c.BindAddress,
		CertDir:       c.TLS.CertDir,
		CertName:      c.TLS.CertName,
		KeyName:       c.TLS.KeyName,
	}

	if secureServing {
		opts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	if secretRef := c.TLS.SecretRef; secretRef != nil {
		opts.TLSOpts = c.TLS.Options(ctx, secretsClient)
	}

	return opts
}

// +k8s:deepcopy-gen=true

// TLSConfig configures TLS certificate management.
type TLSConfig struct {
	// SecretRef is a reference to a secret that contains the server key and certificate.
	SecretRef *corev1.ObjectReference `json:"secretRef,omitempty"`

	// CertDir is the directory that contains the server key and certificate.
	CertDir string `json:"certDir"`

	// CertName is the server certificate name. Defaults to tls.crt.
	CertName string `json:"certName"`

	// KeyName is the server key name. Defaults to tls.key.
	KeyName string `json:"keyName"`
}

func (c *TLSConfig) Options(ctx context.Context, secretsClient client.Client) []func(*tls.Config) {
	var tlsOpts []func(*tls.Config)

	if secretRef := c.SecretRef; secretRef != nil {
		tlsOpts = append(tlsOpts, func(c *tls.Config) {
			logger := ctrl.Log.WithName("tls-client")
			c.GetCertificate = func(clientHello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				logger.Info("getting certificate")

				var secret corev1.Secret
				secretObjectKey := types.NamespacedName{
					Name:      secretRef.Name,
					Namespace: secretRef.Namespace,
				}
				if err := secretsClient.Get(ctx, secretObjectKey, &secret); err != nil {
					return nil, fmt.Errorf("failed to get secret: %w", err)
				}

				cert, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
				if err != nil {
					return nil, fmt.Errorf("failed to parse certificate: %w", err)
				}

				return &cert, nil
			}
		})
	}

	return tlsOpts
}

func SetDefaults_TLSConfig(obj *TLSConfig) {
	if len(obj.CertName) == 0 {
		obj.CertName = "tls.crt"
	}

	if len(obj.KeyName) == 0 {
		obj.KeyName = "tls.key"
	}
}

// SetDefaults_CRMOperator sets defaults for CRMOperator.
// The generated SetObjectDefaults_CRMOperator handles calling nested
// defaults (MetricsServerConfig, WebhookServerConfig, TLSConfig), so this
// function only sets top-level defaults.
func SetDefaults_CRMOperator(obj *CRMOperator) {
	// Top-level defaults are handled by nested SetDefaults_* functions
	// which are called by the generated SetObjectDefaults_CRMOperator.
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &CRMOperator{})
		metav1.AddToGroupVersion(scheme, GroupVersion)
		return nil
	})
}
