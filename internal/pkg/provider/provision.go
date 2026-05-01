// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package provider implements the DigitalOcean infra provider core.
package provider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/digitalocean/godo"
	"github.com/siderolabs/omni/client/pkg/constants"
	"github.com/siderolabs/omni/client/pkg/infra/provision"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"go.uber.org/zap"

	"github.com/ktijssen/omni-digitalocean-infra-provider/internal/pkg/provider/resources"
)

const (
	imageTag        = "omni-talos"
	managedTag      = "omni-managed"
	imageRetry      = 15 * time.Second
	dropletRetry    = 10 * time.Second
	volumeRetry     = 10 * time.Second
	imageWaitMax    = 30 * time.Minute
	createDropletTO = 90 * time.Second
)

// Provisioner provisions Talos nodes as DigitalOcean droplets.
type Provisioner struct {
	client *godo.Client

	sshMu      sync.Mutex
	sshByName  map[string]int
	sshLoaded  bool
}

// NewProvisioner creates a new provisioner.
func NewProvisioner(client *godo.Client) *Provisioner {
	return &Provisioner{
		client:    client,
		sshByName: map[string]int{},
	}
}

// ProvisionSteps implements infra.Provisioner.
func (p *Provisioner) ProvisionSteps() []provision.Step[*resources.Machine] {
	return []provision.Step[*resources.Machine]{
		provision.NewStep("generateSchematic", p.stepGenerateSchematic),
		provision.NewStep("ensureImage", p.stepEnsureImage),
		provision.NewStep("ensureVolumes", p.stepEnsureVolumes),
		provision.NewStep("createDroplet", p.stepCreateDroplet),
		provision.NewStep("waitDroplet", p.stepWaitDroplet),
	}
}

func (p *Provisioner) stepGenerateSchematic(ctx context.Context, logger *zap.Logger, pctx provision.Context[*resources.Machine]) error {
	if pctx.State.TypedSpec().Value.Schematic != "" {
		return nil
	}

	schematic, err := pctx.GenerateSchematicID(ctx, logger, provision.WithoutConnectionParams())
	if err != nil {
		return fmt.Errorf("failed to generate schematic ID: %w", err)
	}

	pctx.State.TypedSpec().Value.Schematic = schematic
	pctx.State.TypedSpec().Value.TalosVersion = pctx.GetTalosVersion()

	logger.Info("schematic generated", zap.String("schematic", schematic), zap.String("talos_version", pctx.GetTalosVersion()))

	return nil
}

func (p *Provisioner) stepEnsureImage(ctx context.Context, logger *zap.Logger, pctx provision.Context[*resources.Machine]) error {
	var data Data
	if err := pctx.UnmarshalProviderData(&data); err != nil {
		return fmt.Errorf("failed to unmarshal provider data: %w", err)
	}

	if data.Region == "" {
		return fmt.Errorf("region is required in machine class data")
	}

	state := pctx.State.TypedSpec().Value
	pctx.State.TypedSpec().Value.Region = data.Region

	imageName := buildImageName(state.Schematic, state.TalosVersion, data.Region)

	if state.ImageId != 0 {
		image, _, err := p.client.Images.GetByID(ctx, int(state.ImageId))
		if err != nil {
			if isNotFound(err) {
				logger.Info("cached image disappeared, will re-upload", zap.Int64("image_id", state.ImageId))

				pctx.State.TypedSpec().Value.ImageId = 0
			} else {
				return provision.NewRetryErrorf(imageRetry, "failed to get image %d: %w", state.ImageId, err)
			}
		} else {
			switch image.Status {
			case "available":
				logger.Info("image available", zap.Int("image_id", image.ID), zap.String("name", image.Name))

				return nil
			case "pending", "":
				logger.Info("image still uploading", zap.Int("image_id", image.ID), zap.String("status", image.Status))

				return provision.NewRetryInterval(imageRetry)
			default:
				logger.Warn("image in unexpected state, re-uploading", zap.Int("image_id", image.ID), zap.String("status", image.Status))

				pctx.State.TypedSpec().Value.ImageId = 0
			}
		}
	}

	if existing, err := p.findImageByName(ctx, imageName); err != nil {
		return provision.NewRetryErrorf(imageRetry, "failed to list images: %w", err)
	} else if existing != nil {
		pctx.State.TypedSpec().Value.ImageId = int64(existing.ID)

		if existing.Status == "available" {
			logger.Info("found existing image", zap.Int("image_id", existing.ID), zap.String("name", existing.Name))

			return nil
		}

		logger.Info("existing image still pending", zap.Int("image_id", existing.ID), zap.String("status", existing.Status))

		return provision.NewRetryInterval(imageRetry)
	}

	imageURL, err := buildImageURL(state.Schematic, state.TalosVersion)
	if err != nil {
		return fmt.Errorf("failed to build image URL: %w", err)
	}

	logger.Info("uploading custom image to DigitalOcean",
		zap.String("name", imageName),
		zap.String("region", data.Region),
		zap.String("url", imageURL))

	created, _, err := p.client.Images.Create(ctx, &godo.CustomImageCreateRequest{
		Name:         imageName,
		Url:          imageURL,
		Region:       data.Region,
		Distribution: "Unknown OS",
		Description:  fmt.Sprintf("Talos %s (schematic %s)", state.TalosVersion, state.Schematic),
		Tags:         []string{imageTag},
	})
	if err != nil {
		return provision.NewRetryErrorf(imageRetry, "failed to create custom image: %w", err)
	}

	pctx.State.TypedSpec().Value.ImageId = int64(created.ID)

	logger.Info("custom image upload started", zap.Int("image_id", created.ID))

	return provision.NewRetryInterval(imageRetry)
}

// stepEnsureVolumes creates one DigitalOcean block-storage volume per entry
// in data.volumes (in order) and stores their IDs in state.VolumeIds.
//
// The step is idempotent: it skips entries that already have an ID recorded
// in state and only creates volumes that don't exist yet, so a crash mid-loop
// never duplicates volumes on retry.
func (p *Provisioner) stepEnsureVolumes(ctx context.Context, logger *zap.Logger, pctx provision.Context[*resources.Machine]) error {
	var data Data
	if err := pctx.UnmarshalProviderData(&data); err != nil {
		return fmt.Errorf("failed to unmarshal provider data: %w", err)
	}

	if len(data.AdditionalVolumes) == 0 {
		return nil
	}

	state := pctx.State.TypedSpec().Value

	if data.Region == "" {
		return fmt.Errorf("region is required in machine class data")
	}

	for i, v := range data.AdditionalVolumes {
		if i < len(state.VolumeIds) && state.VolumeIds[i] != "" {
			continue
		}

		if v.Size <= 0 {
			return fmt.Errorf("additional_volumes[%d].size must be > 0", i)
		}

		name := v.Name
		if name == "" {
			name = fmt.Sprintf("%s-vol%d", pctx.GetRequestID(), i)
		}

		fsType := v.Type
		if fsType == "" {
			fsType = "ext4"
		}

		logger.Info("creating block-storage volume",
			zap.String("name", name),
			zap.Int64("size", v.Size),
			zap.String("region", data.Region),
			zap.String("type", fsType))

		vol, _, err := p.client.Storage.CreateVolume(ctx, &godo.VolumeCreateRequest{
			Region:         data.Region,
			Name:           name,
			SizeGigaBytes:  v.Size,
			FilesystemType: fsType,
			Tags:           []string{managedTag},
		})
		if err != nil {
			return provision.NewRetryErrorf(volumeRetry, "failed to create volume %q: %w", name, err)
		}

		ids := pctx.State.TypedSpec().Value.VolumeIds
		for len(ids) <= i {
			ids = append(ids, "")
		}

		ids[i] = vol.ID
		pctx.State.TypedSpec().Value.VolumeIds = ids
	}

	return nil
}

func (p *Provisioner) stepCreateDroplet(ctx context.Context, logger *zap.Logger, pctx provision.Context[*resources.Machine]) error {
	state := pctx.State.TypedSpec().Value
	if state.DropletId != 0 {
		return nil
	}

	var data Data
	if err := pctx.UnmarshalProviderData(&data); err != nil {
		return fmt.Errorf("failed to unmarshal provider data: %w", err)
	}

	if state.ImageId == 0 {
		return provision.NewRetryErrorf(imageRetry, "waiting for image to be available")
	}

	if data.Size == "" {
		return fmt.Errorf("size is required in machine class data")
	}

	sshKeys, err := p.resolveSSHKeys(ctx, data.SSHKeys)
	if err != nil {
		return fmt.Errorf("invalid ssh_keys: %w", err)
	}

	tags := append([]string{managedTag}, data.Tags...)

	volumes := make([]godo.DropletCreateVolume, 0, len(state.VolumeIds))
	for _, id := range state.VolumeIds {
		if id == "" {
			continue
		}

		volumes = append(volumes, godo.DropletCreateVolume{ID: id})
	}

	req := &godo.DropletCreateRequest{
		Name:              pctx.GetRequestID(),
		Region:            data.Region,
		Size:              data.Size,
		Image:             godo.DropletCreateImage{ID: int(state.ImageId)},
		SSHKeys:           sshKeys,
		Backups:           data.Backups,
		IPv6:              data.IPv6,
		PrivateNetworking: data.PrivateNetworking,
		Monitoring:        data.Monitoring,
		UserData:          pctx.ConnectionParams.JoinConfig,
		VPCUUID:           data.VPCUUID,
		Tags:              tags,
		Volumes:           volumes,
		WithDropletAgent:  godo.PtrTo(false),
	}

	createCtx, cancel := context.WithTimeout(ctx, createDropletTO)
	defer cancel()

	logger.Info("creating droplet",
		zap.String("name", req.Name),
		zap.String("region", req.Region),
		zap.String("size", req.Size),
		zap.Int("image_id", req.Image.ID))

	droplet, _, err := p.client.Droplets.Create(createCtx, req)
	if err != nil {
		return provision.NewRetryErrorf(dropletRetry, "failed to create droplet: %w", err)
	}

	pctx.State.TypedSpec().Value.DropletId = int64(droplet.ID)

	logger.Info("droplet creation started", zap.Int("droplet_id", droplet.ID))

	return provision.NewRetryInterval(dropletRetry)
}

func (p *Provisioner) stepWaitDroplet(ctx context.Context, logger *zap.Logger, pctx provision.Context[*resources.Machine]) error {
	state := pctx.State.TypedSpec().Value
	if state.DropletId == 0 {
		return provision.NewRetryErrorf(dropletRetry, "droplet not yet created")
	}

	droplet, _, err := p.client.Droplets.Get(ctx, int(state.DropletId))
	if err != nil {
		if isNotFound(err) {
			logger.Warn("droplet vanished, clearing state", zap.Int64("droplet_id", state.DropletId))

			pctx.State.TypedSpec().Value.DropletId = 0

			return provision.NewRetryErrorf(dropletRetry, "droplet disappeared, will re-create")
		}

		return provision.NewRetryErrorf(dropletRetry, "failed to get droplet: %w", err)
	}

	switch droplet.Status {
	case "active":
		ip, _ := droplet.PublicIPv4()
		pctx.State.TypedSpec().Value.PublicIpv4 = ip

		logger.Info("droplet active", zap.Int("droplet_id", droplet.ID), zap.String("public_ipv4", ip))

		return nil
	case "new":
		logger.Info("droplet still booting", zap.Int("droplet_id", droplet.ID), zap.String("status", droplet.Status))

		return provision.NewRetryInterval(dropletRetry)
	default:
		return provision.NewRetryErrorf(dropletRetry, "droplet in unexpected state %q", droplet.Status)
	}
}

// Deprovision implements infra.Provisioner.
//
// Order matters: the droplet is deleted first (which detaches its volumes),
// then the per-droplet block-storage volumes are deleted. The cached custom
// image is shared across all droplets in the same (schematic, region) and is
// left in place; image cleanup is out of scope for v1.
func (p *Provisioner) Deprovision(ctx context.Context, logger *zap.Logger, machine *resources.Machine, _ *infra.MachineRequest) error {
	state := machine.TypedSpec().Value

	if state.DropletId != 0 {
		logger.Info("deleting droplet", zap.Int64("droplet_id", state.DropletId))

		_, err := p.client.Droplets.Delete(ctx, int(state.DropletId))
		if err != nil && !isNotFound(err) {
			return fmt.Errorf("failed to delete droplet %d: %w", state.DropletId, err)
		}

		if isNotFound(err) {
			logger.Info("droplet already deleted", zap.Int64("droplet_id", state.DropletId))
		}
	} else {
		logger.Info("no droplet to delete")
	}

	for _, id := range state.VolumeIds {
		if id == "" {
			continue
		}

		logger.Info("deleting block-storage volume", zap.String("volume_id", id))

		_, err := p.client.Storage.DeleteVolume(ctx, id)
		if err != nil && !isNotFound(err) {
			return fmt.Errorf("failed to delete volume %s: %w", id, err)
		}
	}

	return nil
}

// findImageByName searches user-owned custom images for one with the given name.
// Returns nil, nil if not found.
func (p *Provisioner) findImageByName(ctx context.Context, name string) (*godo.Image, error) {
	opt := &godo.ListOptions{Page: 1, PerPage: 200}

	for {
		images, resp, err := p.client.Images.ListUser(ctx, opt)
		if err != nil {
			return nil, err
		}

		for i := range images {
			if images[i].Name == name {
				return &images[i], nil
			}
		}

		if resp == nil || resp.Links == nil || resp.Links.IsLastPage() {
			return nil, nil
		}

		page, err := resp.Links.CurrentPage()
		if err != nil {
			return nil, err
		}

		opt.Page = page + 1
	}
}

func buildImageName(schematic, version, region string) string {
	short := schematic
	if len(short) > 12 {
		short = short[:12]
	}

	return fmt.Sprintf("talos-%s-%s-%s", short, sanitizeVersion(version), region)
}

func sanitizeVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	v = strings.ReplaceAll(v, "+", "-")

	return v
}

func buildImageURL(schematic, version string) (string, error) {
	u, err := url.Parse(constants.ImageFactoryBaseURL)
	if err != nil {
		return "", err
	}

	u = u.JoinPath("image", schematic, version, "digital-ocean-amd64.raw.gz")

	return u.String(), nil
}

// resolveSSHKeys turns each entry of ssh_keys into a
// godo.DropletCreateSSHKey reference by looking up the named key on the
// user's DigitalOcean account. Names are resolved through Keys.List and the
// result is cached for the lifetime of the Provisioner; on a name miss the
// cache is refreshed once before failing.
func (p *Provisioner) resolveSSHKeys(ctx context.Context, in []SSHKey) ([]godo.DropletCreateSSHKey, error) {
	out := make([]godo.DropletCreateSSHKey, 0, len(in))

	for _, k := range in {
		name := strings.TrimSpace(k.Name)
		if name == "" {
			continue
		}

		id, err := p.lookupSSHKeyByName(ctx, name)
		if err != nil {
			return nil, err
		}

		out = append(out, godo.DropletCreateSSHKey{ID: id})
	}

	return out, nil
}

// lookupSSHKeyByName resolves a DigitalOcean SSH key name to its numeric ID.
// The cache is populated on first use and refreshed once on a miss to pick
// up keys added to the account after the cache was filled.
func (p *Provisioner) lookupSSHKeyByName(ctx context.Context, name string) (int, error) {
	if id, ok := p.cachedSSHKeyID(name); ok {
		return id, nil
	}

	if err := p.refreshSSHKeyCache(ctx); err != nil {
		return 0, fmt.Errorf("failed to list ssh keys: %w", err)
	}

	if id, ok := p.cachedSSHKeyID(name); ok {
		return id, nil
	}

	return 0, fmt.Errorf("ssh key with name %q not found in DigitalOcean account; upload it first or reference by ID/fingerprint", name)
}

func (p *Provisioner) cachedSSHKeyID(name string) (int, bool) {
	p.sshMu.Lock()
	defer p.sshMu.Unlock()

	if !p.sshLoaded {
		return 0, false
	}

	id, ok := p.sshByName[name]

	return id, ok
}

func (p *Provisioner) refreshSSHKeyCache(ctx context.Context) error {
	keys := map[string]int{}
	opt := &godo.ListOptions{Page: 1, PerPage: 200}

	for {
		page, resp, err := p.client.Keys.List(ctx, opt)
		if err != nil {
			return err
		}

		for _, k := range page {
			keys[k.Name] = k.ID
		}

		if resp == nil || resp.Links == nil || resp.Links.IsLastPage() {
			break
		}

		next, err := resp.Links.CurrentPage()
		if err != nil {
			return err
		}

		opt.Page = next + 1
	}

	p.sshMu.Lock()
	p.sshByName = keys
	p.sshLoaded = true
	p.sshMu.Unlock()

	return nil
}

// isNotFound reports whether err is a godo 404.
func isNotFound(err error) bool {
	if err == nil {
		return false
	}

	var er *godo.ErrorResponse
	if errors.As(err, &er) && er.Response != nil {
		return er.Response.StatusCode == 404
	}

	return false
}
