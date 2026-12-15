// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"testing"

	compute "cloud.google.com/go/compute/apiv1"
	"cloud.google.com/go/compute/apiv1/computepb"
	"github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm-provider-gcp/config"
	"github.com/cloudbase/garm-provider-gcp/internal/spec"
	"github.com/googleapis/gax-go/v2"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// runLimitCli returns a client over upstream's mock, and the Insert requests it receives.
func runLimitCli(t *testing.T) (*GcpCli, *MockGcpClient, *[]*computepb.InsertInstanceRequest) {
	t.Helper()
	oldWaitOp, oldCloudConfig := WaitOp, spec.DefaultCloudConfigFunc
	t.Cleanup(func() { WaitOp, spec.DefaultCloudConfigFunc = oldWaitOp, oldCloudConfig })
	WaitOp = func(op *compute.Operation, ctx context.Context, opts ...gax.CallOption) error { return nil }
	spec.DefaultCloudConfigFunc = func(params.BootstrapInstance, params.RunnerApplicationDownload, string) (string, error) {
		return "MockUserData", nil
	}
	mockClient := new(MockGcpClient)
	var got []*computepb.InsertInstanceRequest
	mockClient.On("Insert", mock.Anything, mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { got = append(got, args.Get(1).(*computepb.InsertInstanceRequest)) }).
		Return(&compute.Operation{}, nil)
	cli := &GcpCli{
		cfg: &config.Config{
			Zone: "europe-west1-d", ProjectId: "my-project", NetworkID: "my-network",
			SubnetworkID: "my-subnetwork", ExternalIPAccess: true,
		},
		client: mockClient,
	}
	return cli, mockClient, &got
}

func runLimitRunnerSpec() *spec.RunnerSpec {
	return &spec.RunnerSpec{
		Zone:         "europe-west1-d",
		NetworkID:    "my-network",
		SubnetworkID: "my-subnetwork",
		ControllerID: "my-controller",
		NicType:      "VIRTIO_NET",
		DiskSize:     50,
		BootstrapParams: params.BootstrapInstance{
			Name: "garm-instance", Flavor: "n1-standard-1", Image: "projects/p/global/images/i",
			OSType: params.Linux, OSArch: "amd64",
		},
	}
}

func TestCreateInstanceSendsMaxRunDurationAndDelete(t *testing.T) {
	cli, _, got := runLimitCli(t)
	rs := runLimitRunnerSpec()
	rs.MaxRunDurationSeconds = 5400
	rs.InstanceTerminationAction = "DELETE"
	_, err := cli.CreateInstance(context.Background(), rs)
	require.NoError(t, err)
	require.Len(t, *got, 1)
	sched := (*got)[0].InstanceResource.Scheduling
	require.NotNil(t, sched)
	require.Equal(t, int64(5400), sched.GetMaxRunDuration().GetSeconds())
	require.Equal(t, "DELETE", sched.GetInstanceTerminationAction())
	require.Empty(t, sched.GetProvisioningModel())
}

func TestCreateInstanceDefaultActionIsDelete(t *testing.T) {
	cli, _, got := runLimitCli(t)
	rs := runLimitRunnerSpec()
	rs.MaxRunDurationSeconds = 3600 // no action given
	_, err := cli.CreateInstance(context.Background(), rs)
	require.NoError(t, err)
	require.Equal(t, "DELETE", (*got)[0].InstanceResource.Scheduling.GetInstanceTerminationAction())
}

func TestCreateInstanceStopWithoutSpot(t *testing.T) {
	cli, _, got := runLimitCli(t)
	rs := runLimitRunnerSpec()
	rs.MaxRunDurationSeconds = 3600
	rs.InstanceTerminationAction = "STOP"
	_, err := cli.CreateInstance(context.Background(), rs)
	require.NoError(t, err)
	require.Equal(t, "STOP", (*got)[0].InstanceResource.Scheduling.GetInstanceTerminationAction())
}

func TestCreateInstanceNoLimitNoScheduling(t *testing.T) {
	cli, _, got := runLimitCli(t)
	_, err := cli.CreateInstance(context.Background(), runLimitRunnerSpec())
	require.NoError(t, err)
	require.Nil(t, (*got)[0].InstanceResource.Scheduling)
}

func TestCreateInstanceNoServiceAccountsByDefault(t *testing.T) {
	cli, _, got := runLimitCli(t)
	_, err := cli.CreateInstance(context.Background(), runLimitRunnerSpec())
	require.NoError(t, err)
	require.Empty(t, (*got)[0].InstanceResource.ServiceAccounts)
}

func TestCreateInstanceRefusedSpecMakesNoInsert(t *testing.T) {
	bad := map[string]func(*spec.RunnerSpec){
		"below 30 s":          func(r *spec.RunnerSpec) { r.MaxRunDurationSeconds = 29 },
		"above 120 d":         func(r *spec.RunnerSpec) { r.MaxRunDurationSeconds = 120*24*3600 + 1 },
		"negative":            func(r *spec.RunnerSpec) { r.MaxRunDurationSeconds = -5 },
		"action without time": func(r *spec.RunnerSpec) { r.InstanceTerminationAction = "DELETE" },
		"unknown action":      func(r *spec.RunnerSpec) { r.MaxRunDurationSeconds = 3600; r.InstanceTerminationAction = "RESET" },
	}
	for name, mutate := range bad {
		for _, regionalPlacement := range []bool{false, true} {
			cli, mockClient, _ := runLimitCli(t)
			regional := new(MockRegionalGcpClient)
			cli.SetRegionalClient(regional)
			rs := runLimitRunnerSpec()
			if regionalPlacement {
				rs.RegionalPlacement = &spec.RegionalPlacement{Zones: []string{"europe-west1-b", "europe-west1-c"}}
			}
			mutate(rs)
			_, err := cli.CreateInstance(context.Background(), rs)
			require.Error(t, err, name)
			mockClient.AssertNotCalled(t, "Insert", mock.Anything, mock.Anything, mock.Anything)
			regional.AssertNotCalled(t, "BulkInsert", mock.Anything, mock.Anything, mock.Anything)
		}
	}
}

func TestBuildRegionalInsertRequestCarriesMaxRunDuration(t *testing.T) {
	rs := runLimitRunnerSpec()
	rs.RegionalPlacement = &spec.RegionalPlacement{Zones: []string{"us-east4-a", "us-east4-b"}}
	rs.MaxRunDurationSeconds = 5400
	rs.InstanceTerminationAction = "DELETE"
	inst := &computepb.Instance{}
	applyRunLimit(inst, rs)
	req := buildRegionalInsertRequest("my-project", rs, inst)
	sched := req.BulkInsertInstanceResourceResource.InstanceProperties.Scheduling
	require.Equal(t, int64(5400), sched.GetMaxRunDuration().GetSeconds())
	require.Equal(t, "DELETE", sched.GetInstanceTerminationAction())
}

// applyRunLimit joins a Scheduling that other code has set: it adds the limit
// and the action, and keeps the other options.
func TestApplyRunLimitKeepsOtherSchedulingOptions(t *testing.T) {
	rs := runLimitRunnerSpec()
	rs.MaxRunDurationSeconds = 5400
	inst := &computepb.Instance{Scheduling: &computepb.Scheduling{
		ProvisioningModel: proto.String("SPOT"),
		AutomaticRestart:  proto.Bool(false),
		OnHostMaintenance: proto.String("TERMINATE"),
	}}
	applyRunLimit(inst, rs)
	require.Equal(t, int64(5400), inst.Scheduling.GetMaxRunDuration().GetSeconds())
	require.Equal(t, "DELETE", inst.Scheduling.GetInstanceTerminationAction())
	require.Equal(t, "SPOT", inst.Scheduling.GetProvisioningModel())
	require.False(t, inst.Scheduling.GetAutomaticRestart())
	require.Equal(t, "TERMINATE", inst.Scheduling.GetOnHostMaintenance())

	// without a limit, the Scheduling is left as it is, and none is made
	rs.MaxRunDurationSeconds = 0
	inst = &computepb.Instance{}
	applyRunLimit(inst, rs)
	require.Nil(t, inst.Scheduling)
}
