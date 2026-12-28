package build

import (
	"errors"
	"image"
	"os"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
	"www.velocidex.com/golang/velociraptor/constants"
)

func UpdateVersionInfo() error {
	v, err := semver.NewVersion(constants.VERSION)
	if err != nil {
		return err
	}

	var prerelease int64
	prerelease_str := v.Prerelease()
	if prerelease_str != "" {
		if !strings.HasPrefix(prerelease_str, "rc") {
			return errors.New("Prerelease version should start with rc")
		}

		prerelease, err = strconv.ParseInt(prerelease_str[2:], 0, 0)
		if err != nil {
			return errors.New("Prerelease version should start with rc followed by numbers")
		}
	}

	version_bytes := [4]uint16{uint16(v.Major()),
		uint16(v.Minor()),
		uint16(v.Patch()),
		uint16(prerelease)}

	// Build the windows resources to be packed into the binary.
	res := winres.ResourceSet{}
	src, err := os.Open("docs/wix/icon.png")
	if err != nil {
		return err
	}
	img, _, err := image.Decode(src)
	if err != nil {
		return err
	}

	ico, err := winres.NewIconFromImages([]image.Image{img})
	if err != nil {
		return err
	}
	res.SetIcon(winres.Name("APP"), ico)

	manifest := winres.AppManifest{
		Identity: winres.AssemblyIdentity{
			Name:    constants.PROGRAM_NAME,
			Version: version_bytes,
		},
		Description:    "Velociraptor: Digging deeper!",
		Compatibility:  winres.Win10AndAbove,
		ExecutionLevel: winres.HighestAvailable,
		DPIAwareness:   winres.DPIAware,
		LongPathAware:  true,
	}

	res.SetManifest(manifest)

	vi := version.Info{
		FileVersion:    version_bytes,
		ProductVersion: version_bytes,
	}

	// Language 0x0409 (English - US) string table
	vi.Set(0x0409, version.Comments, "")
	vi.Set(0x0409, version.CompanyName, "Rapid 7 Inc")
	vi.Set(0x0409, version.FileDescription, "Velociraptor: Digging Deeper!")
	vi.Set(0x0409, version.FileVersion, constants.VERSION)
	vi.Set(0x0409, version.InternalName, "")
	vi.Set(0x0409, version.LegalCopyright, "Rapid 7 Inc")
	vi.Set(0x0409, version.LegalTrademarks, "AGPL License")
	vi.Set(0x0409, version.OriginalFilename, "Velociraptor.exe")
	vi.Set(0x0409, version.PrivateBuild, "")
	vi.Set(0x0409, version.ProductName, "Velociraptor")
	vi.Set(0x0409, version.ProductVersion, constants.VERSION)
	vi.Set(0x0409, version.SpecialBuild, "")

	res.SetVersionInfo(vi)

	sysoFile, err := os.Create("bin/rsrc_windows_386.syso")
	if err != nil {
		return err
	}
	defer sysoFile.Close()
	err = res.WriteObject(sysoFile, winres.ArchI386)
	if err != nil {
		return err
	}

	sysoFile, err = os.Create("bin/rsrc_windows_amd64.syso")
	if err != nil {
		return err
	}
	defer sysoFile.Close()
	err = res.WriteObject(sysoFile, winres.ArchAMD64)
	if err != nil {
		return err
	}

	sysoFile, err = os.Create("bin/rsrc_windows_arm64.syso")
	if err != nil {
		return err
	}
	defer sysoFile.Close()
	err = res.WriteObject(sysoFile, winres.ArchARM64)
	if err != nil {
		return err
	}

	return nil
}
