package controllers

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	ptpv1 "github.com/k8snetworkplumbingwg/ptp-operator/api/v1"
	ptpv2alpha1 "github.com/k8snetworkplumbingwg/ptp-operator/api/v2alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSyncHardwareConfigStatusPreservesSourcesForMatchedNodes(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, ptpv1.AddToScheme(scheme))
	require.NoError(t, ptpv2alpha1.AddToScheme(scheme))

	profile := "profile"
	hardwareConfig := &ptpv2alpha1.HardwareConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "hardware-config", Namespace: "openshift-ptp"},
		Spec:       ptpv2alpha1.HardwareConfigSpec{RelatedPtpProfileName: profile},
		Status: ptpv2alpha1.HardwareConfigStatus{
			MatchedNodes: []ptpv2alpha1.MatchedNode{
				{
					NodeName:   "node-a",
					PtpProfile: profile,
					Sources: []ptpv2alpha1.SourceStatus{
						{Name: "gnss", Gnss: &ptpv2alpha1.GNSSStatus{TTYDevice: "/dev/ttyACM0"}},
					},
				},
				{NodeName: "node-b", PtpProfile: profile, Sources: []ptpv2alpha1.SourceStatus{{Name: "removed-source"}}},
			},
			Sources: []ptpv2alpha1.SourceStatus{{Name: "legacy-source"}},
		},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(hardwareConfig).
		WithObjects(hardwareConfig).
		Build()
	r := &HardwareConfigReconciler{Client: c, Log: logr.Discard()}

	nodeA, nodeC := "node-a", "node-c"
	ptpConfigList := &ptpv1.PtpConfigList{Items: []ptpv1.PtpConfig{{
		ObjectMeta: metav1.ObjectMeta{Name: "ptp-config"},
		Status: ptpv1.PtpConfigStatus{MatchList: []ptpv1.NodeMatchList{
			{NodeName: &nodeA, Profile: &profile},
			{NodeName: &nodeC, Profile: &profile},
		}},
	}}}

	require.NoError(t, r.syncHardwareConfigStatus(context.Background(), hardwareConfig, ptpConfigList))

	var updated ptpv2alpha1.HardwareConfig
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: hardwareConfig.Name, Namespace: hardwareConfig.Namespace}, &updated))
	assert.Equal(t, []ptpv2alpha1.MatchedNode{
		{
			NodeName:   nodeA,
			PtpProfile: profile,
			Sources: []ptpv2alpha1.SourceStatus{
				{Name: "gnss", Gnss: &ptpv2alpha1.GNSSStatus{TTYDevice: "/dev/ttyACM0"}},
			},
		},
		{NodeName: nodeC, PtpProfile: profile},
	}, updated.Status.MatchedNodes)
	assert.Equal(t, []ptpv2alpha1.SourceStatus{{Name: "legacy-source"}}, updated.Status.Sources)
}
