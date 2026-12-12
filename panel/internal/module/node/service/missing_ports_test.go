package service

import (
	"reflect"
	"testing"
)

func TestMissingPortsZeroValueListsAllRequired(t *testing.T) {
	var s Service
	want := []string{
		"Catalog",
		"NodeGrants",
		"NodeSales",
		"UserGroups",
		"VersionsInUse",
		"IdemCompleter",
		"Usage",
		"Fleet",
		"Defense",
		"ServingSubscriptions",
		"ServingUsers",
		"PlanVersions",
		"ProxyRotator",
		"DeviceSettings",
		"DeviceSubscriptions",
		"DeviceUsers",
		"DevicePlans",
		"Realtime",
		"SiteSettings",
		"ECHSealer",
		"PSKDeriver",
		"TransportPolicy",
		"RetentionSource",
	}
	got := s.MissingPorts()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MissingPorts() = %v, want %v", got, want)
	}
}
