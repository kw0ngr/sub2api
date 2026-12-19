package gemini

import "testing"

func TestDefaultModels_ContainsFallbackCatalogModels(t *testing.T) {
	t.Parallel()

	models := DefaultModels()
	byName := make(map[string]Model, len(models))
	for _, model := range models {
		byName[model.Name] = model
	}

	required := []string{
		"models/gemini-helium",
		"models/gemini-4-helium",
		"models/gemini-4-neon",
		"models/gemini-4-carbon",
		"models/gemini-4-hydrogen",
		"models/gemini-4-argon",
		"models/gemini-3.6-flash",
		"models/gemini-3.5-flash-lite",
		"models/gemini-3.1-flash-lite",
		"models/gemini-3.7-flash",
		"models/gemini-3.8-flash",
		"models/gemini-nano-banana-2.1",
		"models/gemini-3.5-flash",
		"models/gemini-3.1-pro-preview-customtools",
		"models/gemini-3.1-flash-image",
	}

	for _, name := range required {
		model, ok := byName[name]
		if !ok {
			t.Fatalf("expected fallback model %q to exist", name)
		}
		if len(model.SupportedGenerationMethods) == 0 {
			t.Fatalf("expected fallback model %q to advertise generation methods", name)
		}
	}
}

func TestDefaultModels_DoesNotAdvertiseRetiredGemini20Flash(t *testing.T) {
	t.Parallel()

	if HasFallbackModel("gemini-2.0-flash") {
		t.Fatal("retired gemini-2.0-flash must not remain in the fallback catalog")
	}
	if HasFallbackModel("gemini-2.5-flash-image") {
		t.Fatal("retired gemini-2.5-flash-image must not remain in the fallback catalog")
	}
}

func TestHasFallbackModel_RecognizesCustomtoolsModel(t *testing.T) {
	t.Parallel()

	if !HasFallbackModel("gemini-3.1-pro-preview-customtools") {
		t.Fatalf("expected customtools model to exist in fallback catalog")
	}
	if !HasFallbackModel("models/gemini-3.1-pro-preview-customtools") {
		t.Fatalf("expected prefixed customtools model to exist in fallback catalog")
	}
	if HasFallbackModel("gemini-unknown") {
		t.Fatalf("did not expect unknown model to exist in fallback catalog")
	}
}
