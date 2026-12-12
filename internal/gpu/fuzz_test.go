package gpu

import "testing"

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"NVIDIA A100-SXM4-80GB", "Tesla T4", "nvidia-tesla-a100", "NVIDIA RTX PRO 6000 Blackwell Server Edition", "NVIDIA-A100-SXM4-40GB-MIG-1g.5gb", "", "rtx", "80gb", "nvl"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		p := Normalize(name)
		if p == "" {
			t.Fatalf("Normalize(%q) is empty", name)
		}
		// A key is its own key: prices set by key match what the scan normalizes.
		if again := Normalize(string(p)); again != p {
			t.Fatalf("Normalize(%q) = %q, but Normalize(%q) = %q", name, p, p, again)
		}
		if fam := p.Family(); fam == "" || len(fam) > len(p) {
			t.Fatalf("Family(%q) = %q", p, fam)
		}
	})
}

func FuzzParseMIG(f *testing.F) {
	for _, s := range []string{"1g.10gb", "nvidia_com_mig_3g_40gb", "NVIDIA-A100-SXM4-40GB-MIG-1g.5gb", "nvidia_com_gpu", "mig_g_", "0g.1gb"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, ok := ParseMIG(s)
		if !ok {
			return
		}
		if m.Compute <= 0 {
			t.Fatalf("ParseMIG(%q) = %+v with no compute", s, m)
		}
		again, ok := ParseMIG(m.Profile)
		if !ok || again != m {
			t.Fatalf("profile %q from %q does not parse back: %+v %v", m.Profile, s, again, ok)
		}
		if share, _ := m.Share("a100"); share <= 0 || share > 1 {
			t.Fatalf("share %v", share)
		}
	})
}

func FuzzParseDRADevice(f *testing.F) {
	for _, s := range []string{"gpu-0", "gpu-2-mig-1g24gb-19-0", "gpu-1-mig-1g10gb-me-21-6", "gpu-vfio-3", "channel-0", "gpu-", "gpu-0-mig-0g1gb-1-1", "gpu-99999999999999999999"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, ok := ParseDRADevice(s)
		if !ok {
			return
		}
		if d.GPU < 0 {
			t.Fatalf("ParseDRADevice(%q) = %+v", s, d)
		}
		if d.MIG == nil {
			if d.Resource() != "nvidia_com_gpu" {
				t.Fatalf("ParseDRADevice(%q) is a whole GPU of resource %q", s, d.Resource())
			}
			return
		}
		// A MIG device's resource name reads back as its profile.
		if m, ok := ParseMIG(d.Resource()); !ok || m != *d.MIG || d.Passthrough {
			t.Fatalf("ParseDRADevice(%q) = %+v, resource %q reads back as %+v %v", s, d, d.Resource(), m, ok)
		}
	})
}
