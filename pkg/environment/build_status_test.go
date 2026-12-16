package environment

import (
	"testing"
	"time"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBuildStatusFromTasks(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"waiting", "PENDING"},
		{"running", "BUILDING"},
		{"succeeded", "COMPLETED"},
		{"failed", "CREATE_FAILED"},
		{"canceled", ""},
		{"unknown", ""},
	} {
		t.Run(tc.status, func(t *testing.T) {
			tasks := []*devplanev1.Task{{Name: "environment-build", Status: tc.status}}
			assert.Equal(t, tc.want, string(BuildStatusFromTasks(tasks)))
		})
	}
	assert.Empty(t, BuildStatusFromTasks(nil))
}

func TestBuildStatusFromTasksUsesLatestBuild(t *testing.T) {
	older := timestamppb.New(time.Unix(100, 0))
	newer := timestamppb.New(time.Unix(200, 0))
	tasks := []*devplanev1.Task{
		nil,
		{Name: "environment-build", Status: "failed", CreateTime: newer},
		{Name: "environment-build", Status: "waiting", CreateTime: older},
		{Name: "start-environment-instance", Status: "running", CreateTime: timestamppb.New(time.Unix(300, 0))},
	}
	assert.Equal(t, "CREATE_FAILED", string(BuildStatusFromTasks(tasks)))
	assert.Empty(t, BuildStatusFromTasks(tasks[3:]))
}
