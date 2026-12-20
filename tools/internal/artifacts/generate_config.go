// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import "fmt"

func loadGenerationServiceConfig(path string) (*serviceBindingsConfig, error) {
	if path == "" {
		return nil, nil
	}
	return readServiceBindingsConfig(path)
}

func loadGenerationProfile(config Config) (ApplicationProfile, error) {
	profile, err := configuredProfile(config)
	if err != nil {
		return ApplicationProfile{}, err
	}
	if config.TypeScriptOut != "" {
		profile.TypeScript.Out = config.TypeScriptOut
	}
	if config.EmitGo != nil {
		profile.TypeScript.EmitGo = config.EmitGo
	}
	if err := applyPublicationOverrides(&profile, config); err != nil {
		return ApplicationProfile{}, err
	}
	if err := validatePublicationProfile(profile); err != nil {
		return ApplicationProfile{}, err
	}
	if err := validateGoEmission(profile); err != nil {
		return ApplicationProfile{}, err
	}
	return profile, nil
}

func configuredProfile(config Config) (ApplicationProfile, error) {
	profile := ApplicationProfile{FormatVersion: GraphVersion, Name: "adapter-only"}
	if config.ConfigFile != "" {
		loaded, err := readProfile(config.ConfigFile)
		if err != nil {
			return ApplicationProfile{}, err
		}
		profile = loaded
	}
	if config.Profile == nil {
		return profile, nil
	}
	profile = *config.Profile
	if err := validateProfile(profile); err != nil {
		return ApplicationProfile{}, err
	}
	return profile, nil
}

func applyPublicationOverrides(profile *ApplicationProfile, config Config) error {
	if config.OpenAPIOut != "" {
		if profile.OpenAPI == nil {
			return fmt.Errorf("-openapi-out requires an openapi profile section with title, version and server assertions (formatVersion 2)")
		}
		openAPI := *profile.OpenAPI
		openAPI.Out = config.OpenAPIOut
		profile.OpenAPI = &openAPI
	}
	if config.ScreenplayOut == "" {
		return nil
	}
	screenplay := ScreenplayProfile{}
	if profile.Screenplay != nil {
		screenplay = *profile.Screenplay
	}
	screenplay.Out = config.ScreenplayOut
	profile.Screenplay = &screenplay
	return nil
}

func validatePublicationProfile(profile ApplicationProfile) error {
	if profile.OpenAPI != nil && profile.OpenAPI.Out == "" {
		return fmt.Errorf("openapi profile requires an output file: set openapi.out or -openapi-out")
	}
	if profile.Screenplay != nil && profile.Screenplay.Out == "" {
		return fmt.Errorf("screenplay profile requires an output file: set screenplay.out or -screenplay-out")
	}
	// Flag locations may be absolute; renderArtifacts validates their
	// module-relative form once the module root is known.
	return validateProfile(withoutArtifactOuts(profile))
}

func validateGoEmission(profile ApplicationProfile) error {
	if profile.TypeScript.EmitGo == nil || *profile.TypeScript.EmitGo {
		return nil
	}
	if profile.TypeScript.Out == "" {
		return fmt.Errorf("emit-go=false requires TypeScript output")
	}
	return fmt.Errorf("proxy-only publication requires explicit runtime endpoint verification; emit-go=false is not supported")
}
