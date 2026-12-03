package policy

import "slices"

// Never 返回全部角色 fs.never 的并集，按角色名排序后依次去重。eBPF LSM 的禁止表是全局的，用它填。
func (d *Directory) Never() []string {
	return d.union(func(c *Capability) []string { return c.FS.Never })
}

// Egress 返回全部角色 network.egress 的并集。eBPF LSM 的放行表是全局的，用它填（放宽到任一角色允许的地址）。
func (d *Directory) Egress() []string {
	return d.union(func(c *Capability) []string { return c.Network.Egress })
}

func (d *Directory) union(get func(*Capability) []string) []string {
	roles := make([]string, 0, len(d.roles))
	for r := range d.roles {
		roles = append(roles, r)
	}
	slices.Sort(roles)
	seen := map[string]bool{}
	var out []string
	for _, r := range roles {
		for _, v := range get(d.roles[r]) {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}
