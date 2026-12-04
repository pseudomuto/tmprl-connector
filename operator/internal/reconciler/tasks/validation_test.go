package tasks_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
)

func newTask() *v1alpha1.Task {
	return &v1alpha1.Task{
		Name: uuid.NewString(), Namespace: "default",
		Spec: v1alpha1.TaskSpec{
			SiteName: "edge-1",
			Kind:     "noop",
			Manifest: `{"image":"busybox@sha256:` + zeros + `"}`,
			Permissions: []v1alpha1.TaskPermission{
				{Verb: "get", Resource: "configmaps"},
			},
		},
	}
}

const zeros = "0000000000000000000000000000000000000000000000000000000000000000"

func TestTaskValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mutate    func(*v1alpha1.Task)
		wantField string // empty when the Task is valid
	}{
		{name: "a complete task", mutate: func(*v1alpha1.Task) {}},
		{
			name: "no site name",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.SiteName = ""
			},
			wantField: "spec.siteName",
		},
		{
			name: "no manifest",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Manifest = ""
			},
			wantField: "spec.manifest",
		},
		{
			name: "a manifest over the 256 KiB cap",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Manifest = strings.Repeat("a", 262144+1)
			},
			wantField: "spec.manifest",
		},
		{
			name: "a manifest at the cap",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Manifest = strings.Repeat("a", 262144)
			},
		},
		{
			name: "101 permissions",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Permissions = manyPermissions(101)
			},
			wantField: "spec.permissions",
		},
		{
			name: "100 permissions",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Permissions = manyPermissions(100)
			},
		},
		{
			name: "a permission without a verb",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Permissions[0].Verb = ""
			},
			wantField: "spec.permissions[0].verb",
		},
		{
			name: "a retention under 1m",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Retention = &metav1.Duration{Duration: 30 * time.Second}
			},
			wantField: "spec.retention",
		},
		{
			name: "the minimum retention",
			mutate: func(task *v1alpha1.Task) {
				task.Spec.Retention = &metav1.Duration{Duration: time.Minute}
			},
		},
		{
			name:      "a name that isn't a UUID",
			mutate:    func(task *v1alpha1.Task) { task.Name = "not-a-uuid" },
			wantField: "metadata.name",
		},
		{
			name:      "an uppercase UUID name",
			mutate:    func(task *v1alpha1.Task) { task.Name = strings.ToUpper(uuid.NewString()) },
			wantField: "metadata.name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			task := newTask()
			tt.mutate(task)

			err := k8sClient.Create(t.Context(), task)
			if tt.wantField == "" {
				require.NoError(t, err)
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), task) })
				return
			}

			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantField)
		})
	}
}

func TestTaskImmutability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		create  func(*v1alpha1.Task)
		update  func(*v1alpha1.Task)
		wantErr string // empty when the update is allowed
	}{
		{
			name:    "a changed manifest",
			update:  func(task *v1alpha1.Task) { task.Spec.Manifest = `{"image":"other"}` },
			wantErr: "manifest is immutable",
		},
		{
			name:    "a changed kind",
			update:  func(task *v1alpha1.Task) { task.Spec.Kind = "other" },
			wantErr: "kind is immutable",
		},
		{
			name:    "a changed site name",
			update:  func(task *v1alpha1.Task) { task.Spec.SiteName = "edge-2" },
			wantErr: "siteName is immutable",
		},
		{
			name: "changed permissions",
			update: func(task *v1alpha1.Task) {
				task.Spec.Permissions = append(task.Spec.Permissions, v1alpha1.TaskPermission{Verb: "list", Resource: "pods"})
			},
			wantErr: "permissions are immutable",
		},
		{
			name: "a retention added later",
			update: func(task *v1alpha1.Task) {
				task.Spec.Retention = &metav1.Duration{Duration: time.Hour}
			},
			wantErr: "retention is immutable",
		},
		{
			name: "cancel set together with a changed manifest",
			update: func(task *v1alpha1.Task) {
				task.Spec.Cancel = true
				task.Spec.Manifest = `{"image":"other"}`
			},
			wantErr: "manifest is immutable",
		},
		{
			name:   "cancel going from false to true",
			update: func(task *v1alpha1.Task) { task.Spec.Cancel = true },
		},
		{
			name:    "cancel going from true to false",
			create:  func(task *v1alpha1.Task) { task.Spec.Cancel = true },
			update:  func(task *v1alpha1.Task) { task.Spec.Cancel = false },
			wantErr: "cancel can't go from true to false",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			task := newTask()
			if tt.create != nil {
				tt.create(task)
			}
			require.NoError(t, k8sClient.Create(t.Context(), task))
			t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), task) })

			tt.update(task)
			err := k8sClient.Update(t.Context(), task)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}

			require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestTaskWithoutPermissions(t *testing.T) {
	t.Parallel()

	task := newTask()
	task.Spec.Permissions = nil
	require.NoError(t, k8sClient.Create(t.Context(), task))
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), task) })

	t.Run("cancel is accepted", func(t *testing.T) {
		task.Spec.Cancel = true
		require.NoError(t, k8sClient.Update(t.Context(), task))
	})

	t.Run("adding permissions is refused", func(t *testing.T) {
		task.Spec.Permissions = []v1alpha1.TaskPermission{{Verb: "get", Resource: "pods"}}
		err := k8sClient.Update(t.Context(), task)
		require.True(t, apierrors.IsInvalid(err), "expected an Invalid error, got: %v", err)
		require.ErrorContains(t, err, "permissions are immutable")
	})
}

// manyPermissions returns n permissions.
func manyPermissions(n int) []v1alpha1.TaskPermission {
	perms := make([]v1alpha1.TaskPermission, n)
	for i := range perms {
		perms[i] = v1alpha1.TaskPermission{Verb: "get", Resource: "configmaps"}
	}
	return perms
}
