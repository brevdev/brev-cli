package environment

import (
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"

	"github.com/brevdev/brev-cli/pkg/entity"
)

// BuildStatusFromTasks reports the latest environment build attempt, ignoring
// provision, start, and stop tasks. An absent or unrecognized result stays empty.
func BuildStatusFromTasks(tasks []*devplanev1.Task) entity.BuildStatus {
	var latest *devplanev1.Task
	for _, task := range tasks {
		if task.GetName() != "environment-build" {
			continue
		}
		if latest == nil || task.GetCreateTime().AsTime().After(latest.GetCreateTime().AsTime()) {
			latest = task
		}
	}
	switch latest.GetStatus() {
	case "waiting":
		return entity.BuildStatusPending
	case "running":
		return entity.BuildStatusBuilding
	case "succeeded":
		return entity.BuildStatusCompleted
	case "failed":
		return entity.BuildStatusCreateFailed
	default:
		return ""
	}
}
