package autodl

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// ListESDPrivateImages lists custom images for Elastic Deployment (/api/v1/dev/image/private/list).
// Note: readable even without enterprise verification, but returns `image_name` (not `name`).
func (c *Client) ListESDPrivateImages(ctx context.Context, pageIndex, pageSize, offset int) ([]PrivateImageESD, error) {
	if pageIndex <= 0 {
		pageIndex = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	var res pagedList[PrivateImageESD]
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/image/private/list", nil, pagedRequest{
		PageIndex: pageIndex,
		PageSize:  pageSize,
		Offset:    offset,
	}, &res)
	if err == nil && res.List == nil {
		res.List = []PrivateImageESD{}
	}
	return res.List, err
}

// CreateDeployment creates a ReplicaSet, Job, or Container Elastic Deployment (requires enterprise verification).
func (c *Client) CreateDeployment(ctx context.Context, req CreateDeploymentRequest) (string, error) {
	if strings.TrimSpace(req.Name) == "" {
		return "", fmt.Errorf("autodl deployment: name is required")
	}
	switch req.DeploymentType {
	case "ReplicaSet":
		if req.ReplicaNum <= 0 {
			return "", fmt.Errorf("autodl deployment: ReplicaSet requires replica_num > 0")
		}
	case "Job":
		if req.ReplicaNum <= 0 || req.ParallelismNum <= 0 {
			return "", fmt.Errorf("autodl deployment: Job requires replica_num > 0 and parallelism_num > 0")
		}
	case "Container":
		if req.ContainerTemplate.CUDAV <= 0 && req.ContainerTemplate.CUDAFrom <= 0 {
			return "", fmt.Errorf("autodl deployment: Container requires cuda_v")
		}
	default:
		return "", fmt.Errorf("autodl deployment: unsupported deployment_type %q", req.DeploymentType)
	}
	var out struct {
		DeploymentUUID string `json:"deployment_uuid"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/deployment", nil, req, &out)
	return out.DeploymentUUID, err
}

// ListDeployments lists Elastic Deployments filtered optionally by exact name, status, or deployment_uuid.
func (c *Client) ListDeployments(ctx context.Context, pageIndex, pageSize int, name, status, deploymentUUID string) ([]Deployment, error) {
	if pageIndex <= 0 {
		pageIndex = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	body := map[string]any{
		"page_index": pageIndex,
		"page_size":  pageSize,
	}
	if name != "" {
		body["name"] = name
	}
	if status != "" {
		body["status"] = status
	}
	if deploymentUUID != "" {
		body["deployment_uuid"] = deploymentUUID
	}
	var res pagedList[Deployment]
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/deployment/list", nil, body, &res)
	if err == nil && res.List == nil {
		res.List = []Deployment{}
	}
	return res.List, err
}

// ListDeploymentContainers queries scheduled containers under a deployment.
func (c *Client) ListDeploymentContainers(ctx context.Context, deploymentUUID string, released bool, statuses []string, pageIndex, pageSize int) ([]DeploymentContainer, error) {
	if pageIndex <= 0 {
		pageIndex = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	body := map[string]any{
		"deployment_uuid": deploymentUUID,
		"released":        released,
		"page_index":      pageIndex,
		"page_size":       pageSize,
	}
	if len(statuses) > 0 {
		body["status"] = statuses
	}
	var res pagedList[DeploymentContainer]
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/deployment/container/list", nil, body, &res)
	if err == nil && res.List == nil {
		res.List = []DeploymentContainer{}
	}
	return res.List, err
}

// ListContainerEvents fetches incremental container lifecycle events via offset polling.
func (c *Client) ListContainerEvents(ctx context.Context, deploymentUUID, containerUUID string, pageIndex, pageSize, offset int) ([]ContainerEvent, error) {
	if pageIndex <= 0 {
		pageIndex = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	body := map[string]any{
		"deployment_uuid":           deploymentUUID,
		"deployment_container_uuid": containerUUID,
		"page_index":                pageIndex,
		"page_size":                 pageSize,
		"offset":                    offset,
	}
	var res pagedList[ContainerEvent]
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/deployment/container/event/list", nil, body, &res)
	if err == nil && res.List == nil {
		res.List = []ContainerEvent{}
	}
	return res.List, err
}

// StopContainer stops one ESD container, optionally decrementing ReplicaSet replica_num or skipping reuse cache.
func (c *Client) StopContainer(ctx context.Context, containerUUID string, decreaseReplicaNum, noCache bool, cmdBeforeShutdown string) error {
	body := map[string]any{
		"deployment_container_uuid": containerUUID,
		"decrease_one_replica_num":  decreaseReplicaNum,
		"no_cache":                  noCache,
	}
	if cmdBeforeShutdown != "" {
		body["cmd_before_shutdown"] = cmdBeforeShutdown
	}
	return c.doJSON(ctx, http.MethodPut, "/api/v1/dev/deployment/container/stop", nil, body, nil)
}

// SetReplicaNum updates target replicas on a ReplicaSet deployment.
func (c *Client) SetReplicaNum(ctx context.Context, deploymentUUID string, replicaNum int) error {
	return c.doJSON(ctx, http.MethodPut, "/api/v1/dev/deployment/replica_num", nil, map[string]any{
		"deployment_uuid": deploymentUUID,
		"replica_num":     replicaNum,
	}, nil)
}

// StopDeployment stops an active Elastic Deployment (`operate: "stop"`).
func (c *Client) StopDeployment(ctx context.Context, deploymentUUID string) error {
	return c.doJSON(ctx, http.MethodPut, "/api/v1/dev/deployment/operate", nil, map[string]string{
		"deployment_uuid": deploymentUUID,
		"operate":         "stop",
	}, nil)
}

// DeleteDeployment stops and deletes an Elastic Deployment.
func (c *Client) DeleteDeployment(ctx context.Context, deploymentUUID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/dev/deployment", nil, map[string]string{
		"deployment_uuid": deploymentUUID,
	}, nil)
}

// AddBlacklist blacklists the physical host behind a problematic ESD container.
func (c *Client) AddBlacklist(ctx context.Context, containerUUID string, expireMinutes int, comment string) error {
	body := map[string]any{
		"deployment_container_uuid": containerUUID,
	}
	if expireMinutes > 0 {
		body["expire_in_minutes"] = expireMinutes
	}
	if comment != "" {
		body["comment"] = comment
	}
	return c.doJSON(ctx, http.MethodPost, "/api/v1/dev/deployment/blacklist", nil, body, nil)
}

// ListBlacklists retrieves currently active scheduling blacklists.
func (c *Client) ListBlacklists(ctx context.Context) ([]BlacklistEntry, error) {
	list := make([]BlacklistEntry, 0)
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/dev/deployment/blacklist", nil, nil, &list)
	if err == nil && list == nil {
		list = []BlacklistEntry{}
	}
	return list, err
}

// GetDDPOverview fetches prepaid duration package balance (in seconds) via query string.
func (c *Client) GetDDPOverview(ctx context.Context, deploymentUUID string) (DDPOverview, error) {
	q := url.Values{}
	q.Set("deployment_uuid", deploymentUUID)
	var out DDPOverview
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/dev/deployment/ddp/overview", q, nil, &out)
	return out, err
}

// GetRegionGPUStock queries real-time idle & total GPU inventory for one region.
func (c *Client) GetRegionGPUStock(ctx context.Context, req RegionGPUStockRequest) ([]GPUStockItem, error) {
	if strings.TrimSpace(req.RegionSign) == "" {
		return nil, fmt.Errorf("autodl gpu_stock: region_sign is required")
	}
	var rawEntries []map[string]json.RawMessage
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/dev/machine/region/gpu_stock", nil, req, &rawEntries); err != nil {
		return nil, err
	}

	type rawStockVal struct {
		IdleGPUNum  int    `json:"idle_gpu_num"`
		TotalGPUNum int    `json:"total_gpu_num"`
		ChipCorp    string `json:"chip_corp"`
		CPUArch     string `json:"cpu_arch"`
	}

	out := make([]GPUStockItem, 0)
	for _, entry := range rawEntries {
		for model, payload := range entry {
			var v rawStockVal
			if err := json.Unmarshal(payload, &v); err != nil {
				continue
			}
			out = append(out, GPUStockItem{
				Region:       req.RegionSign,
				GPUModel:     model,
				SpecUUIDHint: SpecUUIDHint(model),
				IdleGPUs:     v.IdleGPUNum,
				TotalGPUs:    v.TotalGPUNum,
				ChipCorp:     v.ChipCorp,
				CPUArch:      v.CPUArch,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IdleGPUs != out[j].IdleGPUs {
			return out[i].IdleGPUs > out[j].IdleGPUs
		}
		return out[i].GPUModel < out[j].GPUModel
	})
	return out, nil
}

// ScanRegionsStock concurrently queries GPU availability across multiple datacenters.
func (c *Client) ScanRegionsStock(ctx context.Context, regions []string, baseFilter RegionGPUStockRequest) ([]GPUStockItem, error) {
	if len(regions) == 0 {
		regions = DefaultRegions
	}
	type result struct {
		items []GPUStockItem
		err   error
	}
	ch := make(chan result, len(regions))
	var wg sync.WaitGroup
	for _, r := range regions {
		region := strings.TrimSpace(r)
		if region == "" {
			continue
		}
		wg.Add(1)
		go func(reg string) {
			defer wg.Done()
			req := baseFilter
			req.RegionSign = reg
			items, err := c.GetRegionGPUStock(ctx, req)
			ch <- result{items: items, err: err}
		}(region)
	}
	wg.Wait()
	close(ch)

	all := make([]GPUStockItem, 0)
	var firstErr error
	for res := range ch {
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			continue
		}
		all = append(all, res.items...)
	}
	if len(all) == 0 && firstErr != nil {
		return nil, firstErr
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Region != all[j].Region {
			return all[i].Region < all[j].Region
		}
		if all[i].IdleGPUs != all[j].IdleGPUs {
			return all[i].IdleGPUs > all[j].IdleGPUs
		}
		return all[i].GPUModel < all[j].GPUModel
	})
	return all, nil
}
