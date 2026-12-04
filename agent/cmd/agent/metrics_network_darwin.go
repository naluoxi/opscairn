package main

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/ebitengine/purego"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

func newNetworkSampler(ctx context.Context) (func(*agentv1.HostDetails), func()) {
	read, closeFrameworks := darwinTopologyReader()
	var (
		nextRefresh time.Time
		roles       map[string]agentv1.NetworkRole
		previous    map[string]networkSample
	)
	return func(details *agentv1.HostDetails) {
		if !time.Now().Before(nextRefresh) {
			current, err := read()
			if err != nil {
				current = nil
			}
			if !maps.Equal(current, roles) {
				previous = nil
			}
			roles = current
			nextRefresh = time.Now().Add(networkTopologyInterval)
		}
		if roles == nil {
			details.Unavailable = append(details.Unavailable, "network_topology")
		}
		previous = sampleNetworkCounters(ctx, details, previous, roles)
	}, closeFrameworks
}

var darwinPhysicalPort = regexp.MustCompile(`^en[0-9]+$`)

type darwinLink uint8

const (
	darwinLinkUnknown darwinLink = iota
	darwinLinkPhysical
	darwinLinkPeer
)

func darwinNetworkRole(name, kind string, layered bool, hardware darwinLink) agentv1.NetworkRole {
	switch kind {
	case "Ethernet", "IEEE80211":
		if !layered && darwinPhysicalPort.MatchString(name) {
			switch hardware {
			case darwinLinkPhysical:
				return uplinkRole
			case darwinLinkPeer:
				return internalRole
			}
		}
	case "Bridge", "Bond", "VLAN":
		return logicalRole
	case "PPP", "VPN", "IPSec", "6to4", "Bluetooth", "FireWire":
		return internalRole
	}
	return unknownRole
}

func darwinTopologyReader() (func() (map[string]agentv1.NetworkRole, error), func()) {
	unavailable := func() (map[string]agentv1.NetworkRole, error) {
		return nil, errors.New("network_topology_unavailable")
	}
	const frameworks = "/System/Library/Frameworks/"
	cf, err := purego.Dlopen(frameworks+"CoreFoundation.framework/CoreFoundation", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return unavailable, func() {}
	}
	sc, err := purego.Dlopen(frameworks+"SystemConfiguration.framework/SystemConfiguration", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		purego.Dlclose(cf)
		return unavailable, func() {}
	}
	ioKit, err := purego.Dlopen(frameworks+"IOKit.framework/IOKit", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		purego.Dlclose(sc)
		purego.Dlclose(cf)
		return unavailable, func() {}
	}
	closeFrameworks := func() {
		purego.Dlclose(ioKit)
		purego.Dlclose(sc)
		purego.Dlclose(cf)
	}
	hardware := darwinHardwareReader(ioKit)
	var (
		copyAll               func() uintptr
		bsdName, kind, parent func(uintptr) uintptr
		count                 func(uintptr) int
		item                  func(uintptr, int) uintptr
		getString             func(uintptr, *byte, int, uint32) bool
		release               func(uintptr)
	)
	purego.RegisterLibFunc(&copyAll, sc, "SCNetworkInterfaceCopyAll")
	purego.RegisterLibFunc(&bsdName, sc, "SCNetworkInterfaceGetBSDName")
	purego.RegisterLibFunc(&kind, sc, "SCNetworkInterfaceGetInterfaceType")
	purego.RegisterLibFunc(&parent, sc, "SCNetworkInterfaceGetInterface")
	purego.RegisterLibFunc(&count, cf, "CFArrayGetCount")
	purego.RegisterLibFunc(&item, cf, "CFArrayGetValueAtIndex")
	purego.RegisterLibFunc(&getString, cf, "CFStringGetCString")
	purego.RegisterLibFunc(&release, cf, "CFRelease")

	readString := func(value uintptr) string {
		var buf [256]byte
		const utf8 = 0x08000100
		if value == 0 || !getString(value, &buf[0], len(buf), utf8) {
			return ""
		}
		for n, b := range buf {
			if b == 0 {
				return string(buf[:n])
			}
		}
		return ""
	}
	return func() (map[string]agentv1.NetworkRole, error) {
		interfaces := copyAll()
		if interfaces == 0 {
			return unavailable()
		}
		defer release(interfaces)
		size := count(interfaces)
		if size < 0 || size > 4096 {
			return unavailable()
		}
		result := make(map[string]agentv1.NetworkRole, size)
		for i := 0; i < size; i++ {
			ref := item(interfaces, i)
			name := readString(bsdName(ref))
			if name == "" {
				continue
			}
			linkType, layered := readString(kind(ref)), parent(ref) != 0
			link := darwinLinkUnknown
			if !layered && darwinPhysicalPort.MatchString(name) && (linkType == "IEEE80211" || linkType == "Ethernet") {
				link = hardware(name)
			}
			role := darwinNetworkRole(name, linkType, layered, link)
			if old, exists := result[name]; exists && old != role {
				role = unknownRole // Conflicting records cannot prove a physical port.
			}
			result[name] = role
		}
		return result, nil
	}, closeFrameworks
}

func darwinHardwareReader(ioKit uintptr) func(string) darwinLink {
	var (
		bsdMatching     func(uint32, uint32, string) uintptr
		matchingService func(uint32, uintptr) uint32
		parentEntry     func(uint32, string, *uint32) int32
		conforms        func(uint32, string) uint8
		registryClass   func(uint32, *byte) int32
		release         func(uint32) int32
	)
	purego.RegisterLibFunc(&bsdMatching, ioKit, "IOBSDNameMatching")
	purego.RegisterLibFunc(&matchingService, ioKit, "IOServiceGetMatchingService")
	purego.RegisterLibFunc(&parentEntry, ioKit, "IORegistryEntryGetParentEntry")
	purego.RegisterLibFunc(&conforms, ioKit, "IOObjectConformsTo")
	purego.RegisterLibFunc(&registryClass, ioKit, "IOObjectGetClass")
	purego.RegisterLibFunc(&release, ioKit, "IOObjectRelease")
	return func(name string) darwinLink {
		matching := bsdMatching(0, 0, name)
		if matching == 0 {
			return darwinLinkUnknown
		}
		entry := matchingService(0, matching) // Consumes the matching dictionary.
		if entry == 0 {
			return darwinLinkUnknown
		}
		defer release(entry)
		var provider uint32
		if parentEntry(entry, "IOService", &provider) != 0 || provider == 0 {
			return darwinLinkUnknown
		}
		defer release(provider)
		var class [128]byte // io_name_t
		if registryClass(provider, &class[0]) != 0 {
			return darwinLinkUnknown
		}
		// Peer IP and the USB device-side gadget are exposed as Ethernet
		// interfaces by SystemConfiguration but are not host-side uplinks.
		if conforms(provider, "AppleThunderboltIPPort") != 0 || strings.HasPrefix(string(class[:]), "AppleUSBDeviceNCM") {
			return darwinLinkPeer
		}
		if conforms(provider, "IOEthernetController") != 0 {
			return darwinLinkPhysical
		}
		return darwinLinkUnknown
	}
}
