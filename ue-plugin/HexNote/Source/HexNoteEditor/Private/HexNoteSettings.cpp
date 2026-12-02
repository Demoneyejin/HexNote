// Copyright HexNote. All Rights Reserved.

#include "HexNoteSettings.h"

#include "HAL/FileManager.h"
#include "HAL/PlatformMisc.h"
#include "Interfaces/IPluginManager.h"
#include "Misc/Paths.h"

#include "HexNoteEditorModule.h"

UHexNoteSettings::UHexNoteSettings()
{
	CategoryName = TEXT("Plugins");
	SectionName = TEXT("HexNote");
}

FString UHexNoteSettings::ResolveHexNoteExecutablePath() const
{
	TArray<FString> Candidates;

	// 1. User-configured path
	if (!HexNoteExecutablePath.FilePath.IsEmpty())
	{
		FString Configured = HexNoteExecutablePath.FilePath;
		if (FPaths::IsRelative(Configured))
		{
			Configured = FPaths::ConvertRelativePathToFull(FPaths::ProjectDir(), Configured);
		}
		Candidates.Add(Configured);
	}

	// 2. Beside plugin (Binaries/Win64/hexnote.exe or plugin root)
	if (TSharedPtr<IPlugin> Plugin = IPluginManager::Get().FindPlugin(TEXT("HexNote")))
	{
		const FString PluginDir = Plugin->GetBaseDir();
		Candidates.Add(FPaths::Combine(PluginDir, TEXT("Binaries"), TEXT("Win64"), TEXT("hexnote.exe")));
		Candidates.Add(FPaths::Combine(PluginDir, TEXT("hexnote.exe")));
	}

	// 3. Project-local / developer build default
	Candidates.Add(TEXT("D:/Drivefluence/build/bin/hexnote.exe"));

	// 4. %LOCALAPPDATA%\HexNote\hexnote.exe
	const FString LocalAppData = FPlatformMisc::GetEnvironmentVariable(TEXT("LOCALAPPDATA"));
	if (!LocalAppData.IsEmpty())
	{
		Candidates.Add(FPaths::Combine(LocalAppData, TEXT("HexNote"), TEXT("hexnote.exe")));
	}

	// 5. Search PATH entries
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
