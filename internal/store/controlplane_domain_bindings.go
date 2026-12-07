package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (service *ControlPlaneService) CreateDomainBinding(ctx context.Context, _ uint64, binding DomainBinding) (DomainBinding, uint64, error) {
	var copy DomainBinding
	committed, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		for _, existing := range snapshot.Bindings {
			if existing.FQDN == binding.FQDN && existing.ConfigState != "deleted" {
				return ErrConflict
			}
		}
		copy = binding
		snapshot.Bindings[binding.BindingID] = &copy
		return nil
	})
	if err != nil {
		return DomainBinding{}, 0, err
	}
	return copy, committed.Revision, nil
}

func (service *ControlPlaneService) ListDomainBindings(ctx context.Context) ([]DomainBinding, uint64, error) {
	snapshot, err := service.repository.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	result := make([]DomainBinding, 0, len(snapshot.Bindings))
	for _, binding := range snapshot.Bindings {
		result = append(result, *binding)
	}
	return result, snapshot.Revision, nil
}

func (service *ControlPlaneService) TransitionDomainBinding(ctx context.Context, bindingID string, expectedBindingRevision uint64, configState, runtimeState string, updatedAt time.Time) (DomainBinding, uint64, error) {
	var changed DomainBinding
	committed, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		binding := snapshot.Bindings[bindingID]
		if binding == nil {
			return ErrNotFound
		}
		if binding.Revision != expectedBindingRevision {
			return ErrRevisionConflict
		}
		binding.Revision++
		binding.ConfigState = configState
		binding.RuntimeState = runtimeState
		binding.UpdatedAt = updatedAt
		for taskID, task := range snapshot.Tasks {
			if task.BindingID == bindingID && (task.Status == "pending" || task.Status == "syncing") {
				delete(snapshot.Tasks, taskID)
			}
		}
		changed = *binding
		return nil
	})
	if err != nil {
		return DomainBinding{}, 0, err
	}
	return changed, committed.Revision, nil
}

func normalizedBindingRecordType(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "CNAME") {
		return "CNAME"
	}
	return "AAAA"
}

func (service *ControlPlaneService) QueueReconcileTask(ctx context.Context, bindingID string, expectedBindingRevision uint64, desiredIPv6 string, updatedAt time.Time) (ReconcileTask, error) {
	var queued ReconcileTask
	_, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		binding := snapshot.Bindings[bindingID]
		if binding == nil {
			return ErrNotFound
		}
		if binding.Revision != expectedBindingRevision {
			return ErrRevisionConflict
		}
		if binding.ConfigState != "enabled" {
			return errors.New("domain binding is not enabled")
		}
		for taskID, task := range snapshot.Tasks {
			if task.BindingID == bindingID && (task.Status == "pending" || task.Status == "syncing" || task.Status == "failed") {
				existingDesired := task.DesiredContent
				if existingDesired == "" {
					existingDesired = task.DesiredIPv6
				}
				if task.BindingRevision == binding.Revision && existingDesired == desiredIPv6 {
					queued = *task
					return nil
				}
				delete(snapshot.Tasks, taskID)
			}
		}
		recordType := normalizedBindingRecordType(binding.RecordType)
		queued = ReconcileTask{TaskID: "reconcile-" + bindingID + "-" + fmt.Sprint(binding.Revision), BindingID: bindingID, BindingRevision: binding.Revision, DesiredContent: desiredIPv6, TaskRevision: binding.Revision, Status: "pending", NextAttemptAt: updatedAt}
		if recordType == "CNAME" {
			binding.TargetFQDN = desiredIPv6
		} else {
			binding.DesiredIPv6 = desiredIPv6
			queued.DesiredIPv6 = desiredIPv6
		}
		binding.RuntimeState = "pending"
		binding.UpdatedAt = updatedAt
		snapshot.Tasks[queued.TaskID] = &queued
		return nil
	})
	return queued, err
}

func (service *ControlPlaneService) UpdateDomainBindingObservation(ctx context.Context, bindingID string, expectedBindingRevision uint64, providerRecordID, providerIPv6 string, ttl int, proxied bool, runtimeState, lastError string, updatedAt time.Time) (DomainBinding, error) {
	return service.UpdateDomainBindingProviderObservation(ctx, bindingID, expectedBindingRevision, providerRecordID, "", providerIPv6, ttl, proxied, runtimeState, lastError, updatedAt)
}

func (service *ControlPlaneService) UpdateDomainBindingProviderObservation(ctx context.Context, bindingID string, expectedBindingRevision uint64, providerRecordID, providerRecordType, providerContent string, ttl int, proxied bool, runtimeState, lastError string, updatedAt time.Time) (DomainBinding, error) {
	var changed DomainBinding
	_, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		binding := snapshot.Bindings[bindingID]
		if binding == nil {
			return ErrNotFound
		}
		if binding.Revision != expectedBindingRevision {
			return ErrRevisionConflict
		}
		recordType := normalizedBindingRecordType(binding.RecordType)
		if recordType == "CNAME" {
			if providerRecordID != "" {
				binding.ProviderRecordID = providerRecordID
				if providerRecordType != "" {
					binding.ProviderRecordType = normalizedBindingRecordType(providerRecordType)
				}
				binding.ProviderTarget = providerContent
				if binding.ProviderRecordType == "AAAA" {
					binding.ProviderIPv6 = providerContent
				} else {
					binding.ProviderIPv6 = ""
				}
				if binding.ConfigState == "observing" {
					if ttl > 0 && binding.TTL == 0 {
						binding.TTL = ttl
					}
				}
			} else {
				binding.ProviderRecordID = ""
				binding.ProviderRecordType = ""
				binding.ProviderTarget = ""
				binding.ProviderIPv6 = ""
			}
		} else {
			if providerRecordID == "" {
				binding.ProviderRecordID = ""
				binding.ProviderRecordType = ""
				binding.ProviderIPv6 = ""
			} else {
				binding.ProviderRecordID, binding.ProviderIPv6, binding.TTL, binding.Proxied = providerRecordID, providerContent, ttl, proxied
				if providerRecordType != "" {
					binding.ProviderRecordType = normalizedBindingRecordType(providerRecordType)
				} else {
					binding.ProviderRecordType = "AAAA"
				}
			}
		}
		binding.RuntimeState, binding.LastError, binding.UpdatedAt = runtimeState, lastError, updatedAt
		changed = *binding
		return nil
	})
	return changed, err
}

func (service *ControlPlaneService) MarkReconcileTaskSyncing(ctx context.Context, taskID string) (ReconcileTask, error) {
	var changed ReconcileTask
	_, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		task := snapshot.Tasks[taskID]
		if task == nil {
			return ErrNotFound
		}
		binding := snapshot.Bindings[task.BindingID]
		if binding == nil || binding.Revision != task.BindingRevision || binding.ConfigState != "enabled" {
			delete(snapshot.Tasks, taskID)
			return ErrRevisionConflict
		}
		if task.Status != "pending" {
			return ErrRevisionConflict
		}
		task.Status = "syncing"
		binding.RuntimeState = "syncing"
		changed = *task
		return nil
	})
	return changed, err
}

func (service *ControlPlaneService) CompleteReconcileTask(ctx context.Context, taskID string, providerRecordID, providerIPv6 string, ttl int, proxied bool, errorCategory, errorMessage string, retryable bool, completedAt time.Time) error {
	_, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		task := snapshot.Tasks[taskID]
		if task == nil {
			return ErrNotFound
		}
		binding := snapshot.Bindings[task.BindingID]
		taskDesired := task.DesiredContent
		if taskDesired == "" {
			taskDesired = task.DesiredIPv6
		}
		recordType := ""
		bindingDesired := ""
		if binding != nil {
			recordType = normalizedBindingRecordType(binding.RecordType)
			if recordType == "CNAME" {
				bindingDesired = binding.TargetFQDN
			} else {
				bindingDesired = binding.DesiredIPv6
			}
		}
		if binding == nil || binding.Revision != task.BindingRevision || binding.ConfigState != "enabled" || bindingDesired != taskDesired {
			delete(snapshot.Tasks, taskID)
			return ErrRevisionConflict
		}
		if errorMessage == "" {
			binding.ProviderRecordID = providerRecordID
			binding.ProviderRecordType = recordType
			if recordType == "CNAME" {
				binding.ProviderTarget = providerIPv6
				binding.LastAppliedTarget = taskDesired
				binding.ProviderIPv6 = ""
			} else {
				binding.ProviderIPv6 = providerIPv6
				binding.LastAppliedIPv6 = taskDesired
			}
			binding.TTL, binding.Proxied, binding.RuntimeState, binding.LastError = ttl, proxied, "synced", ""
			binding.LastSyncedAt = &completedAt
			delete(snapshot.Tasks, taskID)
			return nil
		}
		binding.RuntimeState, binding.LastError = "failed", errorCategory+": "+errorMessage
		task.Attempts++
		task.LastError = binding.LastError
		if retryable && task.Attempts < 6 {
			delay := time.Minute * time.Duration(1<<min(task.Attempts-1, 4))
			task.Status = "pending"
			task.NextAttemptAt = completedAt.Add(delay)
		} else {
			task.Status = "failed"
		}
		return nil
	})
	return err
}

func (service *ControlPlaneService) RecoverReconcileTasks(ctx context.Context) ([]ReconcileTask, error) {
	result := []ReconcileTask{}
	_, err := service.update(ctx, func(snapshot *ControlPlaneSnapshot) error {
		result = result[:0]
		for taskID, task := range snapshot.Tasks {
			binding := snapshot.Bindings[task.BindingID]
			if binding == nil || binding.ConfigState != "enabled" || binding.Revision != task.BindingRevision {
				delete(snapshot.Tasks, taskID)
				continue
			}
			if task.Status == "syncing" {
				task.Status = "pending"
			}
			if task.Status == "pending" && !task.NextAttemptAt.After(time.Now().UTC()) {
				result = append(result, *task)
			}
		}
		return nil
	})
	return result, err
}
