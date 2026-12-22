package core

import (
	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

func buildName(providerName, resourceName string) string {
	return providerName + "_core_" + resourceName
}

func Resources() []func() resource.Resource {
	return []func() resource.Resource{
		NewPackageResource,
		NewPackageFeedResource,
		NewTaskResource,
		NewEventResource,
		NewShareResource,
		NewUserResource,
		NewGroupResource,
		NewGroupMembersResource,
		NewSharePermissionResource,
		NewSharePermissionsResource,
		NewCertificateResource,
		NewCertificateBindingResource,
		NewReverseProxyResource,
		NewAccessControlProfileResource,
		NewApplicationPortalResource,
		NewISCSILUNResource,
		NewISCSITargetResource,
		NewUserQuotaResource,
		NewGroupQuotaResource,
		NewACLResource,
		NewShareNFSRulesResource,
		NewDelegatedRolesResource,
		NewApplicationPrivilegesResource,
		NewSpeedLimitResource,
		NewSpeedLimitServiceResource,
		NewDoSProtectionResource,
		NewAutoBlockEntryResource,
		NewSecurityAdvisorAlertResource,
		NewNotificationWebhookResource,
		NewNotificationRuleTemplateResource,
		NewNotificationMailResource,
		NewFTPChrootRulesResource,
		NewRsyncAccountResource,
		NewSMBDFSLinksResource,
		NewStorageScrubbingScheduleResource,
		NewStorageSpaceReclamationScheduleResource,
		NewStorageDedupeScheduleResource,
		NewResourceMonitorAlarmResource,
		NewMediaIndexFoldersResource,
		NewUniversalSearchFolderResource,
	}
}

func DataSources() []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewNetworkDataSource,
		NewUserDataSource,
		NewUsersDataSource,
		NewGroupDataSource,
		NewGroupsDataSource,
		NewShareDataSource,
		NewSharesDataSource,
		NewSharePermissionsDataSource,
		NewPackageDataSource,
		NewPackagesDataSource,
		NewTaskDataSource,
		NewTasksDataSource,
		NewStorageVolumeDataSource,
		NewStorageVolumesDataSource,
		NewStoragePoolsDataSource,
		NewStorageDisksDataSource,
		NewSystemInfoDataSource,
		NewSystemServicesDataSource,
		NewNetworkInterfacesDataSource,
		NewNetworkBondsDataSource,
		NewFirewallProfilesDataSource,
		NewFirewallProfileDataSource,
		NewFirewallAdaptersDataSource,
		NewFirewallCountriesDataSource,
		NewTimeZonesDataSource,
		NewDDNSExternalAddressDataSource,
		NewConfigurationBackupDataSource,
	}
}

func Actions() []func() action.Action {
	return []func() action.Action{
		NewTaskRunAction,
		NewRecycleBinEmptyAction,
		NewPermissionReportAction,
	}
}
