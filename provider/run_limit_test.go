// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"testing"

	compute "cloud.google.com/go/compute/apiv1"
	"cloud.google.com/go/compute/apiv1/computepb"
	"github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm-provider-gcp/config"
	"github.com/cloudbase/garm-provider-gcp/internal/client"
	"github.com/cloudbase/garm-provider-gcp/internal/spec"
	"github.com/googleapis/gax-go/v2"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// createWithExtraSpecs runs a create request, from the extra specs JSON to the
// Insert call on upstream's mock client, and returns the requests Insert saw.
func createWithExtraSpecs(t *testing.T, extra string) ([]*computepb.InsertInstanceRequest, *client.MockGcpClient, error) {
	t.Helper()
	oldFetch, oldCloudConfig, oldWaitOp := spec.DefaultToolFetch, spec.DefaultCloudConfigFunc, client.WaitOp
	t.Cleanup(func() {
		spec.DefaultToolFetch, spec.DefaultCloudConfigFunc, client.WaitOp = oldFetch, oldCloudConfig, oldWaitOp
	})
	spec.DefaultToolFetch = func(params.OSType, params.OSArch, []params.RunnerApplicationDownload) (params.RunnerApplicationDownload, error) {
		return params.RunnerApplicationDownload{
			OS: proto.String("linux"), Architecture: proto.String("amd64"),
			DownloadURL: proto.String("MockURL"), Filename: proto.String("garm-runner"),
		}, nil
	}
	spec.DefaultCloudConfigFunc = func(params.BootstrapInstance, params.RunnerApplicationDownload, string) (string, error) {
		return "MockUserData", nil
	}
	client.WaitOp = func(op *compute.Operation, ctx context.Context, opts ...gax.CallOption) error { return nil }
	mockClient := new(client.MockGcpClient)
	var got []*computepb.InsertInstanceRequest
	mockClient.On("Insert", mock.Anything, mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { got = append(got, args.Get(1).(*computepb.InsertInstanceRequest)) }).
		Return(&compute.Operation{}, nil)
	p := &GcpProvider{gcpCli: &client.GcpCli{}, controllerID: "my-controller"}
	p.gcpCli.SetClient(mockClient)
	p.gcpCli.SetConfig(&config.Config{
		Zone: "europe-west1-d", ProjectId: "my-project", NetworkID: "my-network",
		SubnetworkID: "my-subnetwork", ExternalIPAccess: true,
	})
	_, err := p.CreateInstance(context.Background(), params.BootstrapInstance{
		Name: "garm-instance", Flavor: "n1-standard-1", Image: "projects/p/global/images/i",
		OSType: params.Linux, OSArch: params.Amd64, PoolID: "my-pool",
		ExtraSpecs: json.RawMessage(extra),
	})
	return got, mockClient, err
}

func TestProviderMaxRunDurationReachesInsert(t *testing.T) {
	got, _, err := createWithExtraSpecs(t, `{"max_run_duration": "90m"}`)
	require.NoError(t, err)
	require.Len(t, got, 1)
	sched := got[0].InstanceResource.Scheduling
	require.Equal(t, int64(5400), sched.GetMaxRunDuration().GetSeconds())
	require.Equal(t, "DELETE", sched.GetInstanceTerminationAction())
}

func TestProviderNoServiceAccountsByDefault(t *testing.T) {
	got, _, err := createWithExtraSpecs(t, `{"max_run_duration": "90m"}`)
	require.NoError(t, err)
	require.Empty(t, got[0].InstanceResource.ServiceAccounts)
	got, _, err = createWithExtraSpecs(t, `{}`)
	require.NoError(t, err)
	require.Empty(t, got[0].InstanceResource.ServiceAccounts)
}

func TestProviderRefusedSpecMakesNoInsert(t *testing.T) {
	for _, extra := range []string{
		`{"max_run_duration": "29s"}`,
		`{"max_run_duration": "2881h"}`,
		`{"max_run_duration": "30.5s"}`,
		`{"max_run_duration": "garbage"}`,
		`{"instance_termination_action": "DELETE"}`,
	} {
		got, mockClient, err := createWithExtraSpecs(t, extra)
		require.Error(t, err, extra)
		require.Empty(t, got, extra)
		mockClient.AssertNotCalled(t, "Insert", mock.Anything, mock.Anything, mock.Anything)
	}
}
