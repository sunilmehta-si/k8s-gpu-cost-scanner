package gpu

import (
	"regexp"
	"strconv"
)

// DRADriver is the name NVIDIA's DRA driver for GPUs registers with the kubelet, and so the driver of every device
// it publishes in a ResourceSlice and allocates in a ResourceClaim.
const DRADriver = "gpu.nvidia.com"

// DRADevice is a device NVIDIA's DRA driver publishes, read from its name.
type DRADevice struct {
	// GPU is the minor number of the physical GPU the device is, or is carved from.
	GPU int
	// MIG is the device's profile when it is a MIG device; nil for a whole GPU.
	MIG *MIG
	// Passthrough is true for a whole GPU published for passing through to a virtual machine.
	Passthrough bool
}

// The driver names a whole GPU gpu-<minor>, a MIG device gpu-<minor>-mig-<profile>-<profile id>-<placement>, with
// the profile's dot removed (1g.24gb becomes 1g24gb), and a GPU for passthrough gpu-vfio-<index>.
var (
	draWholeRE = regexp.MustCompile(`^gpu-(\d+)$`)
	draVFIORE  = regexp.MustCompile(`^gpu-vfio-(\d+)$`)
	draMIGRE   = regexp.MustCompile(`^gpu-(\d+)-mig-(\d+)g(\d+)gb.*-\d+-\d+$`)
)

// ParseDRADevice reads a device name of NVIDIA's DRA driver. The second result is false for a name that is none
// of its forms, such as a device of another driver.
func ParseDRADevice(name string) (DRADevice, bool) {
	if m := draWholeRE.FindStringSubmatch(name); m != nil {
		n, err := strconv.Atoi(m[1])
		return DRADevice{GPU: n}, err == nil
	}
	if m := draVFIORE.FindStringSubmatch(name); m != nil {
		n, err := strconv.Atoi(m[1])
		return DRADevice{GPU: n, Passthrough: true}, err == nil
	}
	if m := draMIGRE.FindStringSubmatch(name); m != nil {
		n, err := strconv.Atoi(m[1])
		c, cerr := strconv.Atoi(m[2])
		if err != nil || cerr != nil || c <= 0 {
			return DRADevice{}, false
		}
		return DRADevice{GPU: n, MIG: &MIG{Profile: m[2] + "g." + m[3] + "gb", Compute: c}}, true
	}
	return DRADevice{}, false
}

// Resource is the resource name a device stands for, as kube-state-metrics spells the device plugin's: a whole
// GPU is nvidia_com_gpu and a MIG device nvidia_com_mig_<profile>, so a GPU counts the same however it was handed
// to its pod.
func (d DRADevice) Resource() string {
	if d.MIG == nil {
		return "nvidia_com_gpu"
	}
	m := draProfileRE.FindStringSubmatch(d.MIG.Profile)
	if m == nil {
		return "nvidia_com_gpu"
	}
	return "nvidia_com_mig_" + m[1] + "g_" + m[2] + "gb"
}

var draProfileRE = regexp.MustCompile(`^(\d+)g\.(\d+)gb$`)
