package virtualization

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology/pkg/api/virtualization"
	"github.com/synology-community/terraform-provider-synology/synology/provider/virtualization/models"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

const (
	// guestAPI is VMM's documented API. It counts memory and disks in MB.
	guestAPI       = "SYNO.Virtualization.API.Guest"
	guestActionAPI = "SYNO.Virtualization.API.Guest.Action"
	// guestSettingAPI is the one behind VMM's own Edit dialog, for what the
	// documented one leaves out. It counts memory in KB and disks in bytes,
	// so neither is read or written through it.
	guestSettingAPI = "SYNO.Virtualization.Guest"

	guestTypeGeneral = "general"
	guestTypeVDSM    = "vdsm"
)

// autorunNames are the autostart settings, each at the index VMM uses for it.
var autorunNames = []string{"off", "last_state", "on"}

func autorunCode(name string) int { return slices.Index(autorunNames, name) }

var (
	diskObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"size": types.Int64Type, "image_id": types.StringType, "image_name": types.StringType,
	}}
	networkObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"id": types.StringType, "name": types.StringType, "mac": types.StringType,
	}}
	isoObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"image_id": types.StringType, "boot": types.BoolType,
	}}
)

// known reports whether a value is set and not left for the apply to decide.
func known(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// liveGuest is a guest as VMM has it now.
type liveGuest struct {
	virtualization.Guest
	Type          string
	SerialConsole *bool
	// DataDisks and SystemDisks are the disks' sizes in MB. SystemDisks are
	// the ones VMM adds to a Virtual DSM.
	DataDisks   []int64
	SystemDisks []int64
}

// off reports whether the guest is powered off. Every other status, such as
// one of a guest that is starting, counts as running.
func (g liveGuest) off() bool { return g.Status == "shutdown" || g.Status == "crashed" }

// guestSetting is the part of get_setting's answer the resource uses.
type guestSetting struct {
	IsGeneralVM   *bool `json:"is_general_vm"`
	SerialConsole *bool `json:"serial_console"`
	Disks         []struct {
		ID string `json:"vdisk_id"`
	} `json:"vdisks"`
}

// readGuest reads the guest that by names, by its guest_id or guest_name.
func (f *GuestResource) readGuest(ctx context.Context, by webapi.Params) (liveGuest, error) {
	ctx = webapi.Repeatable(ctx)
	var g liveGuest
	if err := webapi.CallInto(ctx, f.dsm, guestAPI, "get", 1, by, &g.Guest); err != nil {
		return g, err
	}
	if g.ID == "" {
		return g, fmt.Errorf("%s get: DSM returned no guest ID", guestAPI)
	}
	var setting guestSetting
	if err := webapi.CallInto(
		ctx, f.dsm, guestSettingAPI, "get_setting", 1, webapi.Params{"guest_id": g.ID}, &setting,
	); err != nil {
		return g, err
	}

	g.SerialConsole = setting.SerialConsole
	g.Type = guestTypeGeneral
	if setting.IsGeneralVM != nil && !*setting.IsGeneralVM {
		g.Type = guestTypeVDSM
	}
	// The documented API lists every disk; the Edit dialog's leaves out the
	// ones VMM manages itself.
	editable := map[string]bool{}
	for _, d := range setting.Disks {
		editable[d.ID] = true
	}
	for _, d := range g.Disks {
		if g.Type == guestTypeVDSM && !editable[d.ID] {
			g.SystemDisks = append(g.SystemDisks, d.Size)
		} else {
			g.DataDisks = append(g.DataDisks, d.Size)
		}
	}
	return g, nil
}

// gone reports whether VMM's list of guests is without this one.
func (f *GuestResource) gone(ctx context.Context, id string) (bool, error) {
	ctx = webapi.Repeatable(ctx)
	var list virtualization.GuestList
	if err := webapi.CallInto(ctx, f.dsm, guestAPI, "list", 1, nil, &list); err != nil {
		return false, err
	}
	return !slices.ContainsFunc(list.Guests, func(g virtualization.Guest) bool {
		return g.ID == id
	}), nil
}

// power calls poweron or poweroff.
func (f *GuestResource) power(ctx context.Context, id, method string) error {
	return webapi.Write(func() error {
		_, err := webapi.Call(ctx, f.dsm, guestActionAPI, method, 1, webapi.Params{"guest_id": id})
		return err
	})
}

// waitOff waits until the guest is powered off.
func (f *GuestResource) waitOff(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		live, err := f.readGuest(ctx, webapi.Params{"guest_id": id})
		if err != nil {
			return err
		}
		if live.off() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the guest is still %s: %w", live.Status, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

// guestChanges are the parameters to set, by the API that takes them.
type guestChanges struct {
	public   webapi.Params
	internal webapi.Params
}

// write sends the changes. An API with nothing to change is not called.
func (f *GuestResource) write(ctx context.Context, id string, c guestChanges) error {
	return webapi.Write(func() error {
		for _, call := range []struct {
			api    string
			params webapi.Params
		}{{guestSettingAPI, c.internal}, {guestAPI, c.public}} {
			if len(call.params) == 0 {
				continue
			}
			call.params["guest_id"] = id
			if _, err := webapi.Call(ctx, f.dsm, call.api, "set", 1, call.params); err != nil {
				return err
			}
		}
		return nil
	})
}

// changes are the settings where the plan differs from state.
func (m GuestResourceModel) changes(state GuestResourceModel) guestChanges {
	c := guestChanges{public: webapi.Params{}, internal: webapi.Params{}}
	if !m.Name.Equal(state.Name) {
		c.public["new_guest_name"] = m.Name.ValueString()
	}
	if known(m.Description) && !m.Description.Equal(state.Description) {
		c.public["description"] = m.Description.ValueString()
	}
	if known(m.AutoRun) && !m.AutoRun.Equal(state.AutoRun) {
		c.public["autorun"] = autorunCode(m.AutoRun.ValueString())
	}
	if known(m.VcpuNum) && !m.VcpuNum.Equal(state.VcpuNum) {
		c.public["vcpu_num"] = m.VcpuNum.ValueInt64()
	}
	if known(m.VramSize) && !m.VramSize.Equal(state.VramSize) {
		c.public["vram_size"] = m.VramSize.ValueInt64()
	}
	if known(m.SerialConsole) && !m.SerialConsole.Equal(state.SerialConsole) {
		c.internal["serial_console"] = m.SerialConsole.ValueBool()
	}
	return c
}

// needsOff names the changes VMM only makes while the guest is off.
func (m GuestResourceModel) needsOff(state GuestResourceModel) []string {
	c := m.changes(state)
	var names []string
	for _, name := range []string{"vcpu_num", "vram_size", "serial_console"} {
		_, public := c.public[name]
		_, internal := c.internal[name]
		if public || internal {
			names = append(names, name)
		}
	}
	return names
}

// fixedDiffers reports whether the plan differs from state in an argument
// that cannot change. The difference may still be one of notation only.
func (m GuestResourceModel) fixedDiffers(state GuestResourceModel) bool {
	return !m.Type.Equal(state.Type) ||
		!m.StorageID.Equal(state.StorageID) ||
		!m.StorageName.Equal(state.StorageName) ||
		!m.Disks.Equal(state.Disks) ||
		!m.Networks.Equal(state.Networks)
}

// refuseFixed gives an error for each argument that cannot change and that
// asks for something other than what the guest has. Values that are not known
// yet are left for the apply to check.
func (m GuestResourceModel) refuseFixed(
	ctx context.Context,
	state GuestResourceModel,
	live liveGuest,
) diag.Diagnostics {
	var diags diag.Diagnostics
	refuse := func(name string, has, wants any) {
		diags.AddAttributeError(
			path.Root(name),
			"Guest cannot be changed this way",
			fmt.Sprintf(
				"%q has %s = %v, and the configuration asks for %v. The provider does not make this "+
					"change, and does not replace the guest for it. Change the guest in Virtual Machine "+
					"Manager, or the configuration to match it.",
				live.Name,
				name,
				has,
				wants,
			),
		)
	}

	if known(m.Type) && m.Type.ValueString() != live.Type {
		refuse("type", live.Type, m.Type.ValueString())
	}
	if known(m.StorageID) && !m.StorageID.Equal(state.StorageID) &&
		m.StorageID.ValueString() != live.StorageID {
		refuse("storage_id", live.StorageID, m.StorageID.ValueString())
	}
	if known(m.StorageName) && !m.StorageName.Equal(state.StorageName) &&
		!sameName(m.StorageName.ValueString(), live.StorageName) {
		refuse("storage_name", live.StorageName, m.StorageName.ValueString())
	}
	if !m.Disks.Equal(state.Disks) && !m.Disks.IsUnknown() {
		var plan, old []VDiskModel
		diags.Append(m.Disks.ElementsAs(ctx, &plan, false)...)
		diags.Append(state.Disks.ElementsAs(ctx, &old, false)...)
		if !disksMatch(plan, live.DataDisks) || imagesDiffer(plan, old) {
			refuse("disk", fmt.Sprintf("%v MB", live.DataDisks), m.Disks)
		}
	}
	if !m.Networks.Equal(state.Networks) && !m.Networks.IsUnknown() {
		var plan []models.VNic
		diags.Append(m.Networks.ElementsAs(ctx, &plan, false)...)
		if !networksMatch(plan, live.Networks) {
			has := make([]string, 0, len(live.Networks))
			for _, n := range live.Networks {
				has = append(has, fmt.Sprintf("%s (%s)", n.Name, n.Mac))
			}
			refuse("network", has, m.Networks)
		}
	}
	return diags
}

// sameName compares a configured storage or network name with VMM's, the way
// creating a guest resolves it: without case, and "default" is whichever one
// it picked.
func sameName(configured, actual string) bool {
	return strings.EqualFold(configured, actual) || strings.EqualFold(configured, "default")
}

func (m VDiskModel) image() string { return m.ImageID.ValueString() + m.ImageName.ValueString() }

// disksMatch reports whether the configured disks describe the guest's. A
// disk made from an image has the image's size, whatever size says. Two disks
// of one size are one element of the set, so a second one is no difference.
func disksMatch(configured []VDiskModel, sizes []int64) bool {
	left := slices.Clone(sizes)
	var matched []int64
	fromImage := 0
	for _, d := range configured {
		if d.Size.IsUnknown() || d.ImageID.IsUnknown() || d.ImageName.IsUnknown() {
			return true
		}
		if d.image() != "" {
			fromImage++
			continue
		}
		i := slices.Index(left, d.Size.ValueInt64())
		if i < 0 {
			return false
		}
		matched = append(matched, left[i])
		left = slices.Delete(left, i, i+1)
	}
	if fromImage > len(left) {
		return false
	}
	extra := 0
	for _, size := range left {
		if !slices.Contains(matched, size) {
			extra++
		}
	}
	return extra <= fromImage
}

// imagesDiffer reports whether the plan names other images than state does.
// A state without any, as after an import, says nothing about them, and nor
// does a plan with an image that is not known yet.
func imagesDiffer(plan, state []VDiskModel) bool {
	if slices.ContainsFunc(plan, func(d VDiskModel) bool {
		return d.ImageID.IsUnknown() || d.ImageName.IsUnknown()
	}) {
		return false
	}
	images := func(disks []VDiskModel) []string {
		var out []string
		for _, d := range disks {
			if d.image() != "" {
				out = append(out, d.image())
			}
		}
		slices.Sort(out)
		return out
	}
	old, wanted := images(state), images(plan)
	return len(old) > 0 && len(wanted) > 0 && !slices.Equal(old, wanted)
}

// networksMatch reports whether the configured networks describe the guest's
// interfaces. What a block leaves out matches anything.
func networksMatch(configured []models.VNic, actual []virtualization.VNIC) bool {
	if len(configured) != len(actual) {
		return false
	}
	matches := func(c models.VNic, a virtualization.VNIC) bool {
		if known(c.Mac) && !strings.EqualFold(c.Mac.ValueString(), a.Mac) {
			return false
		}
		if known(c.ID) {
			return c.ID.ValueString() == a.ID
		}
		return !known(c.Name) || sameName(c.Name.ValueString(), a.Name)
	}
	// Which block goes with which interface can be ambiguous (one without a
	// MAC address beside one with it), so every assignment is tried.
	var assign func(i int, used []bool) bool
	assign = func(i int, used []bool) bool {
		if i == len(configured) {
			return true
		}
		for j := range actual {
			if used[j] || !matches(configured[i], actual[j]) {
				continue
			}
			used[j] = true
			if assign(i+1, used) {
				return true
			}
			used[j] = false
		}
		return false
	}
	return assign(0, make([]bool, len(actual)))
}

// refresh takes over what VMM has. A storage name, disks or networks written
// another way than VMM reports them stay as written while they still describe
// the guest.
func (m *GuestResourceModel) refresh(ctx context.Context, live liveGuest) diag.Diagnostics {
	var diags diag.Diagnostics

	m.ID = types.StringValue(live.ID)
	m.Name = types.StringValue(live.Name)
	m.StorageID = types.StringValue(live.StorageID)
	if !known(m.StorageName) || !sameName(m.StorageName.ValueString(), live.StorageName) {
		m.StorageName = types.StringValue(live.StorageName)
	}
	m.VcpuNum = types.Int64Value(live.VcpuNum)
	m.VramSize = types.Int64Value(live.VramSize)
	m.Type, m.Description, m.AutoRun = types.StringNull(), types.StringNull(), types.StringNull()
	m.SerialConsole = types.BoolNull()
	m.SystemDiskSizes = types.ListNull(types.Int64Type)
	m.fill(live)

	// run only ever starts a guest, so only a guest that should run and does
	// not is a difference.
	if m.Run.ValueBool() && live.off() {
		m.Run = types.BoolValue(false)
	}

	var disks []VDiskModel
	diags.Append(m.Disks.ElementsAs(ctx, &disks, false)...)
	if m.Disks.IsNull() || !disksMatch(disks, live.DataDisks) {
		var values []attr.Value
		sizes := slices.Clone(live.DataDisks)
		slices.Sort(sizes)
		for _, size := range slices.Compact(sizes) {
			values = append(
				values,
				types.ObjectValueMust(diskObjectType.AttrTypes, map[string]attr.Value{
					"size":       types.Int64Value(size),
					"image_id":   types.StringNull(),
					"image_name": types.StringNull(),
				}),
			)
		}
		m.Disks = setOrNull(diskObjectType, values, &diags)
	}

	var nics []models.VNic
	diags.Append(m.Networks.ElementsAs(ctx, &nics, false)...)
	if m.Networks.IsNull() || !networksMatch(nics, live.Networks) {
		var values []attr.Value
		for _, n := range live.Networks {
			values = append(
				values,
				types.ObjectValueMust(networkObjectType.AttrTypes, map[string]attr.Value{
					"id":   types.StringNull(),
					"name": types.StringValue(n.Name),
					"mac":  types.StringValue(n.Mac),
				}),
			)
		}
		m.Networks = setOrNull(networkObjectType, values, &diags)
	}
	return diags
}

// setOrNull is a block's value: null when there is no block.
func setOrNull(elem attr.Type, values []attr.Value, diags *diag.Diagnostics) types.Set {
	if len(values) == 0 {
		return types.SetNull(elem)
	}
	set, d := types.SetValue(elem, values)
	diags.Append(d...)
	return set
}

// fill gives each computed value that has none yet the guest's.
func (m *GuestResourceModel) fill(live liveGuest) {
	if !known(m.Type) {
		m.Type = types.StringValue(live.Type)
	}
	if !known(m.StorageID) {
		m.StorageID = types.StringValue(live.StorageID)
	}
	if !known(m.Description) {
		m.Description = types.StringValue(live.Description)
	}
	if !known(m.AutoRun) {
		m.AutoRun = types.StringNull()
		if live.AutoRun >= 0 && int(live.AutoRun) < len(autorunNames) {
			m.AutoRun = types.StringValue(autorunNames[live.AutoRun])
		}
	}
	if !known(m.SerialConsole) {
		m.SerialConsole = types.BoolPointerValue(live.SerialConsole)
	}
	if !known(m.SystemDiskSizes) {
		sizes := make([]attr.Value, 0, len(live.SystemDisks))
		for _, size := range live.SystemDisks {
			sizes = append(sizes, types.Int64Value(size))
		}
		m.SystemDiskSizes = types.ListValueMust(types.Int64Type, sizes)
	}
}

// settle completes a plan that was applied, and warns where VMM accepted a
// value and then has another. State keeps the planned value, as Terraform
// requires, and the next plan shows the difference.
func (m *GuestResourceModel) settle(live liveGuest, diags *diag.Diagnostics) {
	m.ID = types.StringValue(live.ID)
	m.fill(live)

	var differing []string
	differs := func(name string, different bool) {
		if different {
			differing = append(differing, name)
		}
	}
	differs("name", m.Name.ValueString() != live.Name)
	differs("description", m.Description.ValueString() != live.Description)
	differs(
		"autorun",
		known(m.AutoRun) && int64(autorunCode(m.AutoRun.ValueString())) != live.AutoRun,
	)
	differs("vcpu_num", m.VcpuNum.ValueInt64() != live.VcpuNum)
	differs("vram_size", m.VramSize.ValueInt64() != live.VramSize)
	differs("serial_console", known(m.SerialConsole) && live.SerialConsole != nil &&
		m.SerialConsole.ValueBool() != *live.SerialConsole)
	if len(differing) > 0 {
		diags.AddWarning(
			"VMM did not keep every value",
			fmt.Sprintf("Virtual Machine Manager has a different value than planned for %s of %q. "+
				"The next plan shows the difference.", strings.Join(differing, ", "), live.Name),
		)
	}
}

// clearUnknowns turns what the plan left unknown into null, for a state saved
// before the guest could be read back.
func (m *GuestResourceModel) clearUnknowns() {
	for _, v := range []*types.String{&m.Type, &m.Description, &m.StorageID, &m.StorageName, &m.AutoRun} {
		if v.IsUnknown() {
			*v = types.StringNull()
		}
	}
	if m.SerialConsole.IsUnknown() {
		m.SerialConsole = types.BoolNull()
	}
	if m.SystemDiskSizes.IsUnknown() {
		m.SystemDiskSizes = types.ListNull(types.Int64Type)
	}
}

func addCreateVDSMError(diags *diag.Diagnostics, name string) {
	diags.AddAttributeError(
		path.Root("type"),
		"A Virtual DSM cannot be created",
		fmt.Sprintf(
			"The provider manages a Virtual DSM but does not create one. Create %q in Virtual "+
				"Machine Manager, then import it by its name.",
			name,
		),
	)
}
