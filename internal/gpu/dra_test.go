package gpu

import "testing"

func TestParseDRADevice(t *testing.T) {
	for _, c := range []struct {
		name        string
		ok          bool
		gpu         int
		profile     string
		compute     int
		passthrough bool
		resource    string
	}{
		{"gpu-0", true, 0, "", 0, false, "nvidia_com_gpu"},
		{"gpu-11", true, 11, "", 0, false, "nvidia_com_gpu"},
		// The example in the driver's source: profile 1g.24gb, profile ID 19, placement 0, on GPU 2.
		{"gpu-2-mig-1g24gb-19-0", true, 2, "1g.24gb", 1, false, "nvidia_com_mig_1g_24gb"},
		{"gpu-0-mig-3g40gb-9-4", true, 0, "3g.40gb", 3, false, "nvidia_com_mig_3g_40gb"},
		// A profile with media extensions keeps its compute and memory.
		{"gpu-1-mig-1g10gb-me-21-6", true, 1, "1g.10gb", 1, false, "nvidia_com_mig_1g_10gb"},
		{"gpu-vfio-3", true, 3, "", 0, true, "nvidia_com_gpu"},
		// Devices of the compute-domain driver, and names that are no device of this one.
		{"channel-0", false, 0, "", 0, false, ""},
		{"daemon-7", false, 0, "", 0, false, ""},
		{"gpu-", false, 0, "", 0, false, ""},
		{"gpu-a", false, 0, "", 0, false, ""},
		{"gpu-0-mig-1g24gb", false, 0, "", 0, false, ""},
		{"gpu-0-mig-0g24gb-19-0", false, 0, "", 0, false, ""},
		{"", false, 0, "", 0, false, ""},
	} {
		d, ok := ParseDRADevice(c.name)
		if ok != c.ok {
			t.Errorf("ParseDRADevice(%q) ok = %v", c.name, ok)
			continue
		}
		if !ok {
			continue
		}
		if d.GPU != c.gpu || d.Passthrough != c.passthrough || d.Resource() != c.resource {
			t.Errorf("ParseDRADevice(%q) = %+v, resource %s", c.name, d, d.Resource())
		}
		switch {
		case c.profile == "" && d.MIG != nil:
			t.Errorf("ParseDRADevice(%q) is a MIG device", c.name)
		case c.profile != "" && (d.MIG == nil || d.MIG.Profile != c.profile || d.MIG.Compute != c.compute):
			t.Errorf("ParseDRADevice(%q) MIG = %+v", c.name, d.MIG)
		}
		// The resource name reads back as the same profile, so a device counts like the device plugin's slice.
		if d.MIG != nil {
			if m, ok := ParseMIG(d.Resource()); !ok || m != *d.MIG {
				t.Errorf("ParseMIG(%q) = %+v, %v", d.Resource(), m, ok)
			}
		}
	}
}
