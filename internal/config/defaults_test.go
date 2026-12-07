package config_test

import (
	"path/filepath"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"

	"go.miloapis.com/crm/internal/config"
)

func TestDecodingEmptyOperatorConfigAppliesDefaults(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := config.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := config.RegisterDefaults(scheme); err != nil {
		t.Fatal(err)
	}
	codecs := serializer.NewCodecFactory(scheme, serializer.EnableStrict)

	data := []byte("apiVersion: apiserver.config.miloapis.com/v1alpha1\nkind: CRMOperator\n")
	var cfg config.CRMOperator
	if err := runtime.DecodeInto(codecs.UniversalDecoder(), data, &cfg); err != nil {
		t.Fatal(err)
	}

	if cfg.MetricsServer.SecureServing == nil || !*cfg.MetricsServer.SecureServing {
		t.Errorf("MetricsServer.SecureServing = %v, want true", cfg.MetricsServer.SecureServing)
	}
	if cfg.MetricsServer.BindAddress != ":8443" {
		t.Errorf("MetricsServer.BindAddress = %q, want %q", cfg.MetricsServer.BindAddress, ":8443")
	}
	if filepath.Base(cfg.MetricsServer.TLS.CertDir) != "serving-certs" {
		t.Errorf("MetricsServer.TLS.CertDir = %q, want a serving-certs directory", cfg.MetricsServer.TLS.CertDir)
	}
	if cfg.MetricsServer.TLS.CertName != "tls.crt" || cfg.MetricsServer.TLS.KeyName != "tls.key" {
		t.Errorf("MetricsServer.TLS cert/key = %q/%q, want tls.crt/tls.key", cfg.MetricsServer.TLS.CertName, cfg.MetricsServer.TLS.KeyName)
	}
	// zz_generated.defaults.go is maintained by hand (defaulter-gen doesn't
	// find this package's tag), so this guards the onboarding defaults' call.
	if cfg.Onboarding.InvitationTTL.Duration != 7*24*time.Hour {
		t.Errorf("Onboarding.InvitationTTL = %v, want seven days", cfg.Onboarding.InvitationTTL.Duration)
	}
	if cfg.Onboarding.AccessNamespace != "milo-system" || cfg.Onboarding.EmailNamespace != "milo-system" {
		t.Errorf("Onboarding namespaces = %q/%q, want milo-system", cfg.Onboarding.AccessNamespace, cfg.Onboarding.EmailNamespace)
	}
	if cfg.Onboarding.CustomerRole != "crm.miloapis.com-onboarding-customer" {
		t.Errorf("Onboarding.CustomerRole = %q", cfg.Onboarding.CustomerRole)
	}
	if cfg.Onboarding.InvitationEmailTemplate != "emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate" {
		t.Errorf("Onboarding.InvitationEmailTemplate = %q", cfg.Onboarding.InvitationEmailTemplate)
	}
	if cfg.Onboarding.CompletionEmailTemplate != "emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate" {
		t.Errorf("Onboarding.CompletionEmailTemplate = %q", cfg.Onboarding.CompletionEmailTemplate)
	}
	if cfg.Onboarding.OnboardingURL != "https://cloud.datum.net/onboarding" {
		t.Errorf("Onboarding.OnboardingURL = %q", cfg.Onboarding.OnboardingURL)
	}
}
