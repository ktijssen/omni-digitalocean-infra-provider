// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package provider

// Data is the per-machine provider config supplied via the MachineClass.
type Data struct {
	Region            string             `yaml:"region"`
	Size              string             `yaml:"size"`
	VPCUUID           string             `yaml:"vpc_uuid,omitempty"`
	SSHKeys           []SSHKey           `yaml:"ssh_keys,omitempty"`
	Tags              []string           `yaml:"tags,omitempty"`
	AdditionalVolumes []AdditionalVolume `yaml:"additional_volumes,omitempty"`
	IPv6              bool               `yaml:"ipv6,omitempty"`
	Monitoring        bool               `yaml:"monitoring,omitempty"`
	Backups           bool               `yaml:"backups,omitempty"`
	PrivateNetworking bool               `yaml:"private_networking,omitempty"`
}

// SSHKey references an SSH key already uploaded to the user's DigitalOcean
// account by name.
type SSHKey struct {
	Name string `yaml:"name"`
}

// AdditionalVolume describes a block-storage volume that the provider
// creates per droplet, attaches at create time, and deletes on deprovision.
type AdditionalVolume struct {
	Size int64  `yaml:"size"`
	Type string `yaml:"type,omitempty"`
	Name string `yaml:"name,omitempty"`
}
