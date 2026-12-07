// SPDX-License-Identifier: AGPL-3.0-only

package cmd

import (
	"flag"
	"fmt"
	"os"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	"go.miloapis.com/instrumentation/buildinfo"
	"go.miloapis.com/instrumentation/logging"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
	examplev1alpha1 "go.miloapis.com/crm/api/example/v1alpha1"
	"go.miloapis.com/crm/internal/config"
	crmcontroller "go.miloapis.com/crm/internal/controller/crm"
	examplecontroller "go.miloapis.com/crm/internal/controller/example"
	crmwebhookv1alpha1 "go.miloapis.com/crm/internal/webhook/crm/v1alpha1"
	examplewebhookv1alpha1 "go.miloapis.com/crm/internal/webhook/example/v1alpha1"
)

var (
	scheme = runtime.NewScheme()
	codecs = serializer.NewCodecFactory(scheme, serializer.EnableStrict)
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(config.AddToScheme(scheme))
	utilruntime.Must(config.RegisterDefaults(scheme))
	utilruntime.Must(crmv1alpha1.AddToScheme(scheme))
	// Records other services own that CRM's webhooks read references to.
	utilruntime.Must(resourcemanagerv1alpha1.AddToScheme(scheme))
	utilruntime.Must(iamv1alpha1.AddToScheme(scheme))
	utilruntime.Must(notificationv1alpha1.AddToScheme(scheme))
	utilruntime.Must(billingv1alpha1.AddToScheme(scheme))
	utilruntime.Must(examplev1alpha1.AddToScheme(scheme))
}

// Leader election takes a lease in the namespace set by --leader-elect-namespace
// (kube-system, which exists on the Milo API server). This is a framework-level
// requirement, not tied to any reconciler.
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=create;get;update

// The manager discovers the API groups it serves and watches at startup.
// +kubebuilder:rbac:urls=/api;/api/*;/apis;/apis/*,verbs=get

func newOperatorCommand(info BuildInfo) *cobra.Command {
	var (
		enableLeaderElection    bool
		leaderElectionNamespace string
		probeAddr               string
		serverConfigFile        string
	)

	opts := zap.Options{}

	cmd := &cobra.Command{
		Use:   "operator",
		Short: "Run the crm operator (controller-runtime manager)",
		RunE: func(cmd *cobra.Command, args []string) error {
			buildinfo.SetVersion(info.Version)
			ctrl.SetLogger(logging.New(&opts))

			setupLog := ctrl.Log.WithName("setup")
			setupLog.Info("starting crm operator",
				"version", info.Version,
				"gitCommit", info.GitCommit,
				"gitTreeState", info.GitTreeState,
				"buildDate", info.BuildDate,
			)

			var serverConfig config.CRMOperator
			var configData []byte
			if len(serverConfigFile) > 0 {
				var err error
				configData, err = os.ReadFile(serverConfigFile)
				if err != nil {
					return fmt.Errorf("reading server config from %q: %w", serverConfigFile, err)
				}
			}

			if err := runtime.DecodeInto(codecs.UniversalDecoder(), configData, &serverConfig); err != nil {
				return fmt.Errorf("decoding server config: %w", err)
			}

			setupLog.Info("server config loaded", "kubeconfigPath", serverConfig.KubeconfigPath)

			cfg, err := serverConfig.RestConfig()
			if err != nil {
				return fmt.Errorf("loading rest config: %w", err)
			}

			ctx := ctrl.SetupSignalHandler()

			bootstrapClient, err := client.New(cfg, client.Options{Scheme: scheme})
			if err != nil {
				return fmt.Errorf("creating bootstrap client: %w", err)
			}

			metricsServerOptions := serverConfig.MetricsServer.Options(ctx, bootstrapClient)

			var webhookServer webhook.Server
			if serverConfig.WebhookServer != nil {
				webhookServer = webhook.NewServer(
					serverConfig.WebhookServer.Options(ctx, bootstrapClient),
				)
			} else {
				setupLog.Info("webhookServer not configured; admission webhook server disabled")
			}

			mgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme:                  scheme,
				Metrics:                 metricsServerOptions,
				WebhookServer:           webhookServer,
				HealthProbeBindAddress:  probeAddr,
				LeaderElection:          enableLeaderElection,
				LeaderElectionID:        "crm.miloapis.com",
				LeaderElectionNamespace: leaderElectionNamespace,
				Cache:                   cache.Options{ByObject: crmcontroller.ProvisionedCacheOptions()},
			})
			if err != nil {
				return fmt.Errorf("starting manager: %w", err)
			}

			if err = (&examplecontroller.ResourceReconciler{}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating example Resource controller: %w", err)
			}

			onboardings := &crmcontroller.OnboardingReconciler{
				Client:                  mgr.GetClient(),
				APIReader:               mgr.GetAPIReader(),
				InvitationTTL:           serverConfig.Onboarding.InvitationTTL.Duration,
				AccessNamespace:         serverConfig.Onboarding.AccessNamespace,
				CustomerRole:            serverConfig.Onboarding.CustomerRole,
				EmailNamespace:          serverConfig.Onboarding.EmailNamespace,
				InvitationEmailTemplate: serverConfig.Onboarding.InvitationEmailTemplate,
				OnboardingURL:           serverConfig.Onboarding.OnboardingURL,
			}
			if err = onboardings.SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating onboarding controller: %w", err)
			}
			if err = (&crmcontroller.RedemptionReconciler{OnboardingReconciler: onboardings}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating redemption controller: %w", err)
			}

			if err = (&crmcontroller.PlatformAccessReconciler{
				Client: mgr.GetClient(),
			}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating platform access controller: %w", err)
			}

			if err = (&crmcontroller.ProvisioningReconciler{
				Client:                  mgr.GetClient(),
				APIReader:               mgr.GetAPIReader(),
				OwnerRole:               serverConfig.Onboarding.OwnerRole,
				OwnerRoleNamespace:      serverConfig.Onboarding.OwnerRoleNamespace,
				AccessNamespace:         serverConfig.Onboarding.AccessNamespace,
				EmailNamespace:          serverConfig.Onboarding.EmailNamespace,
				CompletionEmailTemplate: serverConfig.Onboarding.CompletionEmailTemplate,
				StaffPortalURL:          serverConfig.Onboarding.StaffPortalURL,
			}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating provisioning controller: %w", err)
			}

			if err = (&crmcontroller.PersonReconciler{
				Client:    mgr.GetClient(),
				APIReader: mgr.GetAPIReader(),
			}).SetupWithManager(mgr); err != nil {
				return fmt.Errorf("creating Person controller: %w", err)
			}

			if err = examplewebhookv1alpha1.SetupResourceWebhookWithManager(mgr); err != nil {
				return fmt.Errorf("creating example Resource webhook: %w", err)
			}

			if err = crmwebhookv1alpha1.SetupWebhooksWithManager(mgr); err != nil {
				return fmt.Errorf("creating CRM webhooks: %w", err)
			}

			if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
				return fmt.Errorf("setting up health check: %w", err)
			}
			if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
				return fmt.Errorf("setting up ready check: %w", err)
			}

			setupLog.Info("starting manager")
			if err := mgr.Start(ctx); err != nil {
				return fmt.Errorf("running manager: %w", err)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	cmd.Flags().BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	cmd.Flags().StringVar(&leaderElectionNamespace, "leader-elect-namespace", "", "The namespace to use for leader election.")
	cmd.Flags().StringVar(&serverConfigFile, "server-config", "", "Path to the server config file.")

	// zap.Options.BindFlags accepts *flag.FlagSet (stdlib). Bridge via pflag's
	// AddGoFlagSet so the zap flags are surfaced on the cobra command.
	zapFlags := flag.NewFlagSet("zap", flag.ContinueOnError)
	opts.BindFlags(zapFlags)
	cmd.Flags().AddGoFlagSet(zapFlags)

	return cmd
}
