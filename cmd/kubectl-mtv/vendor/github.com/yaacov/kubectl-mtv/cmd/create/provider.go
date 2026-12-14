package create

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/cli-runtime/pkg/genericclioptions"

	"github.com/yaacov/kubectl-mtv/pkg/cmd/create/provider"
	"github.com/yaacov/kubectl-mtv/pkg/cmd/create/provider/providerutil"
	"github.com/yaacov/kubectl-mtv/pkg/util/client"
	"github.com/yaacov/kubectl-mtv/pkg/util/flags"
)

// NewProviderCmd creates the provider creation command
func NewProviderCmd(kubeConfigFlags *genericclioptions.ConfigFlags) *cobra.Command {
	var name, secret string
	providerType := flags.NewProviderTypeFlag()

	// Add Provider credential flags
	var url, username, password, cacert, token string
	var insecureSkipTLS bool
	var vddkInitImage string
	sdkEndpointType := flags.NewSdkEndpointTypeFlag()

	// VSphere VDDK specific flags
	var useVddkAioOptimization bool
	var vddkBufSizeIn64K, vddkBufCount int
	esxiCloneMethod := flags.NewEsxiCloneMethodFlag()

	// OpenStack specific flags
	var domainName, projectName, regionName string

	// EC2 specific flags
	var ec2Region, ec2TargetRegion, ec2TargetAZ string
	var ec2TargetAccessKeyID, ec2TargetSecretKey string
	var autoTargetCredentials bool

	// HyperV specific flags
	var smbUrl, smbUser, smbPassword string
	var hypervMgmtType string

	// Azure specific flags
	var azureTenantID, azureSubscriptionID, azureClientID, azureClientSecret string
	var azureResourceGroup, azureTargetRegion, azureSnapshotSku, azureSnapshotResourceGroup, azureVolumeSnapshotClass string

	// Nutanix specific flags
	var nutanixPrismType, nutanixClusterUUID string

	var dryRun bool
	var outputFormat string

	// Check if MTV_VDDK_INIT_IMAGE environment variable is set
	if envVddkInitImage := os.Getenv("MTV_VDDK_INIT_IMAGE"); envVddkInitImage != "" {
		vddkInitImage = envVddkInitImage
	}

	cmd := &cobra.Command{
		Use:   "provider",
		Short: "Create a new provider",
		Long: `Create a new MTV provider to connect to a virtualization platform.

Providers represent source or target environments for VM migrations. Supported types:
  - vsphere: VMware vSphere/vCenter (requires VDDK init image for migration)
  - ovirt: Red Hat Virtualization (oVirt/RHV)
  - openstack: OpenStack cloud platform
  - ova: OVA files from NFS share
  - openshift: Target OpenShift cluster (usually named 'host')
  - ec2: Amazon EC2 instances
  - hyperv: Microsoft Hyper-V
  - azure: Microsoft Azure VMs
  - nutanix: Nutanix Prism (Central or Element)

Credentials can be provided directly via flags or through an existing Kubernetes secret.`,
		Example: `  # Create a vSphere provider
  kubectl-mtv create provider --name vsphere-prod \
    --type vsphere \
    --url https://vcenter.example.com/sdk \
    --username admin@vsphere.local \
    --password 'secret' \
    --vddk-init-image quay.io/kubev2v/vddk:latest

  # Create an oVirt provider
  kubectl-mtv create provider --name ovirt-prod \
    --type ovirt \
    --url https://rhv-manager.example.com/ovirt-engine/api \
    --username admin@internal \
    --password 'secret'

  # Create a local OpenShift host provider (auto-detects cluster API)
  kubectl-mtv create provider --name host --type openshift

  # Create a remote OpenShift target provider
  kubectl-mtv create provider --name remote-cluster \
    --type openshift \
    --url https://api.cluster.example.com:6443 \
    --provider-token 'eyJhbGciOiJSUzI1NiIsInR5...'

  # Create an OpenStack provider
  kubectl-mtv create provider --name openstack-prod \
    --type openstack \
    --url https://keystone.example.com:5000/v3 \
    --username admin \
    --password 'secret' \
    --provider-domain-name Default \
    --provider-project-name admin

  # Create a HyperV provider
  kubectl-mtv create provider --name my-hyperv \
    --type hyperv \
    --url https://192.168.1.100 \
    --username Administrator \
    --password 'MyPassword' \
    --smb-url '//192.168.1.100/VMShare'

  # Create an Azure provider
  kubectl-mtv create provider --name my-azure \
    --type azure \
    --azure-tenant-id "$AZURE_TENANT_ID" \
    --azure-subscription-id "$AZURE_SUBSCRIPTION_ID" \
    --azure-client-id "$AZURE_CLIENT_ID" \
    --azure-client-secret "$AZURE_CLIENT_SECRET" \
    --azure-resource-group "my-resource-group"

  # Create a Nutanix provider
  kubectl-mtv create provider --name my-nutanix \
    --type nutanix \
    --url https://prism.example.com:9440 \
    --username admin \
    --password 'secret' \
    --nutanix-prism-type central \
    --nutanix-cluster-uuid 00000000-0000-0000-0000-000000000000`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := flags.ResolveNameArg(&name, args); err != nil {
				return err
			}
			if name == "" {
				return fmt.Errorf("--name is required")
			}

			// Resolve the appropriate namespace based on context and flags
			namespace := client.ResolveNamespace(kubeConfigFlags)

			// Check if cacert starts with @ and load from file if so
			if strings.HasPrefix(cacert, "@") {
				filePath := cacert[1:]
				fileContent, err := os.ReadFile(filePath)
				if err != nil {
					return err
				}
				cacert = string(fileContent)
			}

			if !dryRun && outputFormat != "" {
				return fmt.Errorf("--output flag can only be used with --dry-run")
			}
			if dryRun && outputFormat != "" && outputFormat != "json" && outputFormat != "yaml" {
				return fmt.Errorf("invalid output format for dry-run: %s. Valid formats are: json, yaml", outputFormat)
			}
			resolvedFormat := outputFormat
			if dryRun && resolvedFormat == "" {
				resolvedFormat = "yaml"
			}

			options := providerutil.ProviderOptions{
				Name:                       name,
				Namespace:                  namespace,
				Secret:                     secret,
				URL:                        url,
				Username:                   username,
				Password:                   password,
				CACert:                     cacert,
				InsecureSkipTLS:            insecureSkipTLS,
				VddkInitImage:              vddkInitImage,
				SdkEndpoint:                sdkEndpointType.GetValue(),
				Token:                      token,
				DomainName:                 domainName,
				ProjectName:                projectName,
				RegionName:                 regionName,
				UseVddkAioOptimization:     useVddkAioOptimization,
				VddkBufSizeIn64K:           vddkBufSizeIn64K,
				VddkBufCount:               vddkBufCount,
				EsxiCloneMethod:            esxiCloneMethod.GetValue(),
				EC2Region:                  ec2Region,
				EC2TargetRegion:            ec2TargetRegion,
				EC2TargetAZ:                ec2TargetAZ,
				EC2TargetAccessKeyID:       ec2TargetAccessKeyID,
				EC2TargetSecretKey:         ec2TargetSecretKey,
				AutoTargetCredentials:      autoTargetCredentials,
				SMBUrl:                     smbUrl,
				SMBUser:                    smbUser,
				SMBPassword:                smbPassword,
				HyperVMgmtType:             hypervMgmtType,
				AzureTenantID:              azureTenantID,
				AzureSubscriptionID:        azureSubscriptionID,
				AzureClientID:              azureClientID,
				AzureClientSecret:          azureClientSecret,
				AzureResourceGroup:         azureResourceGroup,
				AzureTargetRegion:          azureTargetRegion,
				AzureSnapshotSku:           azureSnapshotSku,
				AzureSnapshotResourceGroup: azureSnapshotResourceGroup,
				AzureVolumeSnapshotClass:   azureVolumeSnapshotClass,
				NutanixPrismType:           nutanixPrismType,
				NutanixClusterUUID:         nutanixClusterUUID,
				DryRun:                     dryRun,
				OutputFormat:               resolvedFormat,
			}

			return provider.Create(kubeConfigFlags, providerType.GetValue(), options)
		},
	}

	cmd.Flags().StringVarP(&name, "name", "M", "", "Provider name")
	cmd.Flags().VarP(providerType, "type", "t", "Provider type (openshift, vsphere, ovirt, openstack, ova, ec2, hyperv, azure, nutanix)")
	cmd.Flags().StringVar(&secret, "secret", "", "Secret containing provider credentials (name or namespace/name)")

	// Provider credential flags
	cmd.Flags().StringVarP(&url, "url", "U", "", "Provider URL (omit for local OpenShift host provider)")
	cmd.Flags().StringVarP(&username, "username", "u", "", "Provider credentials username")
	cmd.Flags().StringVarP(&password, "password", "p", "", "Provider credentials password")
	cmd.Flags().StringVar(&cacert, "cacert", "", "Provider CA certificate (use @filename to load from file)")
	cmd.Flags().BoolVar(&insecureSkipTLS, "provider-insecure-skip-tls", false, "Skip TLS verification when connecting to the provider")

	// OpenShift specific flags
	cmd.Flags().StringVarP(&token, "provider-token", "T", "", "Provider authentication token")

	// vSphere specific flags
	cmd.Flags().StringVar(&vddkInitImage, "vddk-init-image", vddkInitImage, "Virtual Disk Development Kit (VDDK) container init image path")
	cmd.Flags().Var(sdkEndpointType, "sdk-endpoint", "SDK endpoint type (vcenter or esxi)")
	cmd.Flags().BoolVar(&useVddkAioOptimization, "use-vddk-aio-optimization", false, "Enable VDDK AIO optimization for improved disk transfer performance")
	cmd.Flags().IntVar(&vddkBufSizeIn64K, "vddk-buf-size-in-64k", 0, "VDDK buffer size in 64K units (VixDiskLib.nfcAio.Session.BufSizeIn64K)")
	cmd.Flags().IntVar(&vddkBufCount, "vddk-buf-count", 0, "VDDK buffer count (VixDiskLib.nfcAio.Session.BufCount)")
	cmd.Flags().Var(esxiCloneMethod, "esxi-clone-method", "ESXi clone method for vSphere provider (vib or ssh)")

	// OpenStack specific flags
	cmd.Flags().StringVar(&domainName, "provider-domain-name", "", "OpenStack domain name")
	cmd.Flags().StringVar(&projectName, "provider-project-name", "", "OpenStack project name")
	cmd.Flags().StringVar(&regionName, "provider-region-name", "", "OpenStack region name")
	cmd.Flags().StringVar(&regionName, "region", "", "Region name (alias for --provider-region-name)")

	// EC2 specific flags
	cmd.Flags().StringVar(&ec2Region, "ec2-region", "", "AWS region where source EC2 instances are located")
	cmd.Flags().StringVar(&ec2TargetRegion, "target-region", "", "Target region for migrations (defaults to provider region)")
	cmd.Flags().StringVar(&ec2TargetAZ, "target-az", "", "Target availability zone for migrations (auto-detected from worker nodes if omitted)")
	cmd.Flags().StringVar(&ec2TargetAccessKeyID, "target-access-key-id", "", "Target AWS account access key ID (for cross-account migrations)")
	cmd.Flags().StringVar(&ec2TargetSecretKey, "target-secret-access-key", "", "Target AWS account secret access key (for cross-account migrations)")
	cmd.Flags().BoolVar(&autoTargetCredentials, "auto-target-credentials", false, "Automatically fetch target AWS credentials from cluster and target-az from worker nodes")

	// HyperV specific flags
	cmd.Flags().StringVar(&smbUrl, "smb-url", "", "SMB share URL for HyperV (e.g., //server/share)")
	cmd.Flags().StringVar(&smbUser, "smb-user", "", "SMB username (defaults to HyperV username)")
	cmd.Flags().StringVar(&smbPassword, "smb-password", "", "SMB password (defaults to HyperV password)")
	cmd.Flags().StringVar(&hypervMgmtType, "hyperv-management-type", "", "Hyper-V management type (standalone|cluster)")

	// Azure specific flags
	cmd.Flags().StringVar(&azureTenantID, "azure-tenant-id", "", "Azure AD tenant ID")
	cmd.Flags().StringVar(&azureSubscriptionID, "azure-subscription-id", "", "Azure subscription ID containing source VMs")
	cmd.Flags().StringVar(&azureClientID, "azure-client-id", "", "Azure service principal application (client) ID")
	cmd.Flags().StringVar(&azureClientSecret, "azure-client-secret", "", "Azure service principal secret")
	cmd.Flags().StringVar(&azureResourceGroup, "azure-resource-group", "", "Azure resource group containing source VMs (optional; omit to inventory the whole subscription)")
	cmd.Flags().StringVar(&azureTargetRegion, "azure-target-region", "", "Target region for cross-region migrations (optional)")
	cmd.Flags().StringVar(&azureSnapshotSku, "azure-snapshot-sku", "", "Snapshot SKU (Standard_LRS, Standard_ZRS, Premium_LRS; default: Standard_ZRS)")
	cmd.Flags().StringVar(&azureSnapshotResourceGroup, "azure-snapshot-resource-group", "", "Resource group for snapshots (required when --azure-resource-group is omitted)")
	cmd.Flags().StringVar(&azureVolumeSnapshotClass, "azure-volume-snapshot-class", "", "VolumeSnapshotClass name override (auto-discovered from disk.csi.azure.com if omitted)")

	// Nutanix specific flags
	cmd.Flags().StringVar(&nutanixPrismType, "nutanix-prism-type", "", "Nutanix Prism endpoint type (central or element)")
	cmd.Flags().StringVar(&nutanixClusterUUID, "nutanix-cluster-uuid", "", "Nutanix cluster UUID (used with Prism Central)")

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Output Provider CR(s) to stdout instead of creating them")
	cmd.Flags().StringVarP(&outputFormat, "output", "o", "", "Output format for dry-run (json, yaml). Defaults to yaml when --dry-run is used")

	// Add completion for provider type flag
	if err := cmd.RegisterFlagCompletionFunc("type", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return providerType.GetValidValues(), cobra.ShellCompDirectiveNoFileComp
	}); err != nil {
		panic(err)
	}

	// Add completion for sdk-endpoint flag
	if err := cmd.RegisterFlagCompletionFunc("sdk-endpoint", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return sdkEndpointType.GetValidValues(), cobra.ShellCompDirectiveNoFileComp
	}); err != nil {
		panic(err)
	}

	// Add completion for esxi-clone-method flag
	if err := cmd.RegisterFlagCompletionFunc("esxi-clone-method", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return esxiCloneMethod.GetValidValues(), cobra.ShellCompDirectiveNoFileComp
	}); err != nil {
		panic(err)
	}

	if err := cmd.RegisterFlagCompletionFunc("nutanix-prism-type", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{"central", "element"}, cobra.ShellCompDirectiveNoFileComp
	}); err != nil {
		panic(err)
	}

	flags.MarkRequiredForMCP(cmd, "name")
	if err := cmd.MarkFlagRequired("type"); err != nil {
		panic(err)
	}

	return cmd
}
