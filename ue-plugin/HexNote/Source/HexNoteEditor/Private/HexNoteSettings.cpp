// Copyright HexNote. All Rights Reserved.

#include "HexNoteSettings.h"

#include "HAL/FileManager.h"
#include "HAL/PlatformMisc.h"
#include "Interfaces/IPluginManager.h"
#include "Misc/Paths.h"

#include "HexNoteEditorModule.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteSettings, Log, All);

UHexNoteSettings::UHexNoteSettings()
{
	CategoryName = TEXT("Plugins");
	SectionName = TEXT("HexNote");
}

FString UHexNoteSettings::ResolveHexNoteExecutablePath() const
{
	TArray<FString> Candidates;

	// 1. User-configured path. When set, it is authoritative: if it can't be
	// found we fail loudly rather than fall through to some other hexnote.exe,
	// because an older build ignores --headless, never writes server.json, and
	// the panel just times out with no hint of which exe actually ran.
	const FString Configured = HexNoteExecutablePath.FilePath.TrimStartAndEnd().TrimQuotes();
	if (!Configured.IsEmpty())
	{
		TArray<FString> ConfiguredCandidates;
		if (FPaths::IsRelative(Configured))
		{
			// The Project Settings file picker stores paths relative to the engine
			// binaries dir (DesktopPlatform's OpenFileDialog runs ConvertToRelativePath,
			// i.e. relative to FPlatformProcess::BaseDir()), which is what the
			// single-argument ConvertRelativePathToFull resolves against. A hand-typed
			// relative path more likely means the project dir, so try that second.
			ConfiguredCandidates.Add(FPaths::ConvertRelativePathToFull(Configured));
			ConfiguredCandidates.Add(FPaths::ConvertRelativePathToFull(FPaths::ProjectDir(), Configured));
		}
		else
		{
			ConfiguredCandidates.Add(Configured);
		}

		for (FString Candidate : ConfiguredCandidates)
		{
			FPaths::NormalizeFilename(Candidate);
			if (FPaths::FileExists(Candidate))
			{
				return Candidate;
			}
		}

		UE_LOG(LogHexNoteSettings, Warning,
			TEXT("HexNote Executable Path '%s' was not found (tried: %s). Not falling back to auto-detection."),
			*Configured, *FString::Join(ConfiguredCandidates, TEXT(", ")));
		return FString();
	}

	// 2. Beside plugin (Binaries/Win64/hexnote.exe or plugin root)
	if (TSharedPtr<IPlugin> Plugin = IPluginManager::Get().FindPlugin(TEXT("HexNote")))
	{
		const FString PluginDir = Plugin->GetBaseDir();
		Candidates.Add(FPaths::Combine(PluginDir, TEXT("Binaries"), TEXT("Win64"), TEXT("hexnote.exe")));
		Candidates.Add(FPaths::Combine(PluginDir, TEXT("hexnote.exe")));
	}

	// 3. %LOCALAPPDATA%\HexNote\hexnote.exe
	const FString LocalAppData = FPlatformMisc::GetEnvironmentVariable(TEXT("LOCALAPPDATA"));
	if (!LocalAppData.IsEmpty())
	{
		Candidates.Add(FPaths::Combine(LocalAppData, TEXT("HexNote"), TEXT("hexnote.exe")));
	}

	// 4. Search PATH entries
	const FString PathEnv = FPlatformMisc::GetEnvironmentVariable(TEXT("PATH"));
	if (!PathEnv.IsEmpty())
	{
		TArray<FString> PathDirs;
		PathEnv.ParseIntoArray(PathDirs, TEXT(";"), true);
		for (const FString& Dir : PathDirs)
		{
			const FString Trimmed = Dir.TrimStartAndEnd().TrimQuotes();
			if (!Trimmed.IsEmpty())
			{
				Candidates.Add(FPaths::Combine(Trimmed, TEXT("hexnote.exe")));
			}
		}
	}

	for (const FString& Candidate : Candidates)
	{
		FString Normalized = Candidate;
		FPaths::NormalizeFilename(Normalized);
		if (FPaths::FileExists(Normalized))
		{
			return FPaths::ConvertRelativePathToFull(Normalized);
		}
	}

	return FString();
}

#if WITH_EDITOR
void UHexNoteSettings::PostEditChangeProperty(FPropertyChangedEvent& PropertyChangedEvent)
{
	Super::PostEditChangeProperty(PropertyChangedEvent);

	if (FHexNoteEditorModule::IsAvailable())
	{
		FHexNoteEditorModule::Get().OnSettingsChanged();
	}
}
#endif
