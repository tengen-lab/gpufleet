package autodl

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CreateInstancePro creates a PAYG Instance Pro container and returns its `instance_uuid`.
// Note: AutoDL automatically boots newly created Pro instances; do not call PowerOn afterward.
func (c *Client) CreateInstancePro(ctx context.Context, req CreateInstanceProRequest) (string, error) {
	if strings.TrimSpace(req.GPUSpecUUID) == "" {
		return "", fmt.Errorf("autodl create: gpu_spec_uuid is required")
	}
	if req.ReqGPUAmount < 1 || req.ReqGPUAmount > 4 {
		return "", fmt.Errorf("autodl create: req_gpu_amount must be between 1 and 4, got %d", req.ReqGPUAmount)
	}
	if strings.TrimSpace(req.ImageUUID) == "" {
		return "", fmt.Errorf("autodl create: image_uuid is required")
	}
	if req.ExpandSystemDiskByGB < 0 || req.ExpandSystemDiskByGB > 500 {
		return "", fmt.Errorf("autodl create: expand_system_disk_by_gb must be 0..500, got %d", req.ExpandSystemDiskByGB)
	}
	if req.CUDAVersionFrom <= 0 {
		req.CUDAVersionFrom = 118
	}
	var uuidStr string
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/create", nil, req, &uuidStr)
	return uuidStr, err
}

// GetInstanceProStatus queries instance status using URL query string (`?instance_uuid=...`),
// matching AutoDL's real backend behavior despite official docs mistakenly showing a JSON body.
func (c *Client) GetInstanceProStatus(ctx context.Context, instanceUUID string) (string, error) {
	if strings.TrimSpace(instanceUUID) == "" {
		return "", fmt.Errorf("autodl status: instance_uuid is required")
	}
	q := url.Values{}
	q.Set("instance_uuid", instanceUUID)
	var status string
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/dev/instance/pro/status", q, nil, &status)
	return status, err
}

// GetInstanceProSnapshot fetches full SSH/Jupyter/port details via URL query string.
func (c *Client) GetInstanceProSnapshot(ctx context.Context, instanceUUID string) (InstanceProSnapshot, error) {
	if strings.TrimSpace(instanceUUID) == "" {
		return InstanceProSnapshot{}, fmt.Errorf("autodl snapshot: instance_uuid is required")
	}
	q := url.Values{}
	q.Set("instance_uuid", instanceUUID)
	var snap InstanceProSnapshot
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/dev/instance/pro/snapshot", q, nil, &snap)
	return snap, err
}

// ListInstancesPro lists active (unreleased) Instance Pro containers.
func (c *Client) ListInstancesPro(ctx context.Context, pageIndex, pageSize int) ([]InstanceProSummary, int, error) {
	if pageIndex <= 0 {
		pageIndex = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	var res pagedList[InstanceProSummary]
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/list", nil, pagedRequest{
		PageIndex: pageIndex,
		PageSize:  pageSize,
	}, &res)
	if err == nil && res.List == nil {
		res.List = []InstanceProSummary{}
	}
	return res.List, res.ResultTotal, err
}

// ListAllInstancesPro paginates all unreleased Instance Pro containers.
func (c *Client) ListAllInstancesPro(ctx context.Context) ([]InstanceProSummary, error) {
	all := make([]InstanceProSummary, 0)
	for page := 1; ; page++ {
		items, _, err := c.ListInstancesPro(ctx, page, 50)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < 50 {
			break
		}
	}
	return all, nil
}

// PowerOnInstancePro boots a currently shutdown Instance Pro container (`payload: "gpu"`).
func (c *Client) PowerOnInstancePro(ctx context.Context, instanceUUID, startCommand string) (PowerOnResponse, error) {
	if strings.TrimSpace(instanceUUID) == "" {
		return PowerOnResponse{}, fmt.Errorf("autodl power_on: instance_uuid is required")
	}
	body := map[string]any{
		"instance_uuid": instanceUUID,
		"payload":       "gpu",
	}
	if strings.TrimSpace(startCommand) != "" {
		body["start_command"] = startCommand
	}
	var out PowerOnResponse
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/power_on", nil, body, &out)
	return out, err
}

// PowerOffInstancePro shuts down an Instance Pro container.
func (c *Client) PowerOffInstancePro(ctx context.Context, instanceUUID string) error {
	if strings.TrimSpace(instanceUUID) == "" {
		return fmt.Errorf("autodl power_off: instance_uuid is required")
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/power_off", nil, map[string]string{
		"instance_uuid": instanceUUID,
	}, nil)
}

// ReleaseInstancePro permanently destroys an already-shutdown Instance Pro container.
func (c *Client) ReleaseInstancePro(ctx context.Context, instanceUUID string) error {
	if strings.TrimSpace(instanceUUID) == "" {
		return fmt.Errorf("autodl release: instance_uuid is required")
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/release", nil, map[string]string{
		"instance_uuid": instanceUUID,
	}, nil)
}

// SafeReleaseInstancePro executes the mandatory state machine:
// power_off (if not already shutdown/shutting_down) -> poll until status == "shutdown" -> release.
// Optional onStep callback receives intermediate step labels for live UI tracking.
func (c *Client) SafeReleaseInstancePro(ctx context.Context, instanceUUID string, pollInterval time.Duration, onStep func(step string)) ([]string, error) {
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	steps := make([]string, 0)
	record := func(step string) {
		steps = append(steps, step)
		if onStep != nil {
			onStep(step)
		}
	}

	status, err := c.GetInstanceProStatus(ctx, instanceUUID)
	if err != nil {
		return steps, fmt.Errorf("check initial status: %w", err)
	}
	record("initial_status=" + status)

	if status != StatusShutdown {
		if status != StatusShuttingDown {
			record("power_off")
			if err := c.PowerOffInstancePro(ctx, instanceUUID); err != nil {
				return steps, fmt.Errorf("power_off %s: %w", instanceUUID, err)
			}
		}
		record("shutting_down")
		for {
			select {
			case <-ctx.Done():
				return steps, fmt.Errorf("wait shutdown %s: %w", instanceUUID, ctx.Err())
			case <-time.After(pollInterval):
			}
			cur, err := c.GetInstanceProStatus(ctx, instanceUUID)
			if err != nil {
				return steps, fmt.Errorf("poll status %s: %w", instanceUUID, err)
			}
			if cur == StatusShutdown {
				status = cur
				break
			}
		}
		record("shutdown")
	}

	record("releasing")
	if err := c.ReleaseInstancePro(ctx, instanceUUID); err != nil {
		return steps, fmt.Errorf("release %s: %w", instanceUUID, err)
	}
	record("released")
	return steps, nil
}

// SaveInstanceProImage snapshots a shutdown Instance Pro container into a private image.
// Enforces the undocumented server precondition that the instance must be in `shutdown` state.
func (c *Client) SaveInstanceProImage(ctx context.Context, instanceUUID, imageName string) (string, error) {
	if strings.TrimSpace(instanceUUID) == "" || strings.TrimSpace(imageName) == "" {
		return "", fmt.Errorf("autodl image/save: instance_uuid and image_name are required")
	}
	status, err := c.GetInstanceProStatus(ctx, instanceUUID)
	if err != nil {
		return "", fmt.Errorf("check status before image/save: %w", err)
	}
	if status != StatusShutdown {
		return "", fmt.Errorf("%w: current status is %q", ErrInvalidState, status)
	}
	var out struct {
		ImageUUID string `json:"image_uuid"`
	}
	err = c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/image/save", nil, map[string]string{
		"instance_uuid": instanceUUID,
		"image_name":    imageName,
	}, &out)
	return out.ImageUUID, err
}

// ListInstanceProPrivateImages returns private images saved under Instance Pro.
func (c *Client) ListInstanceProPrivateImages(ctx context.Context, pageIndex, pageSize int) ([]PrivateImagePro, int, error) {
	if pageIndex <= 0 {
		pageIndex = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	var res pagedList[PrivateImagePro]
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/instance/pro/image/private/list", nil, pagedRequest{
		PageIndex: pageIndex,
		PageSize:  pageSize,
	}, &res)
	return res.List, res.ResultTotal, err
}
