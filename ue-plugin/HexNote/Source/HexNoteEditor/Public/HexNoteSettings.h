// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "Engine/DeveloperSettings.h"
#include "Engine/EngineTypes.h"
#include "HexNoteSettings.generated.h"

/**
 * Project-level HexNote plugin settings (stored in Config/DefaultHexNote.ini so
 * teammates share WorkspaceDriveFolderId via version control).
 */
UCLASS(Config = HexNote, DefaultConfig, meta = (DisplayName = "HexNote"))
class HEXNOTEEDITOR_API UHexNoteSettings : public UDeveloperSettings
{
	GENERATED_BODY()

public:
	UHexNoteSettings();

	/** Shared Google Drive folder ID for this Unreal project's HexNote workspace. */
	UPROPERTY(Config, EditAnywhere, Category = "Workspace", meta = (DisplayName = "Workspace Drive Folder ID"))
	FString WorkspaceDriveFolderId;

	/** Optional explicit path to hexnote.exe (absolute, or relative to the engine binaries dir as the file picker saves it). When set, only this path is used. Leave empty to auto-detect beside the plugin (Binaries/Win64), %LOCALAPPDATA%\HexNote\hexnote.exe, or PATH. */
	UPROPERTY(Config, EditAnywhere, Category = "Daemon", meta = (DisplayName = "HexNote Executable Path", FilePathFilter = "Executable (*.exe)|*.exe"))
	FFilePath HexNoteExecutablePath;

	/** Automatically start the local HexNote headless daemon if not already running when opening HexNote in Unreal Editor. */
	UPROPERTY(Config, EditAnywhere, Category = "Daemon", meta = (DisplayName = "Auto-Start HexNote Daemon"))
	bool AutoStartDaemon = true;

	/** Query HexNote backlinks inside Asset, Actor, and Graph Node context menus. */
	UPROPERTY(Config, EditAnywhere, Category = "Editor Integration", meta = (DisplayName = "Show Backlinks in Context Menus"))
	bool bShowBacklinksInContextMenu = true;

	//~ Begin UDeveloperSettings Interface
	virtual FName GetContainerName() const override { return TEXT("Project"); }
	virtual FName GetCategoryName() const override { return TEXT("Plugins"); }
	virtual FName GetSectionName() const override { return TEXT("HexNote"); }
	//~ End UDeveloperSettings Interface

	/** Resolves the effective hexnote.exe path using settings + standard fallback locations. */
	FString ResolveHexNoteExecutablePath() const;

	static const UHexNoteSettings* Get() { return GetDefault<UHexNoteSettings>(); }

#if WITH_EDITOR
	virtual void PostEditChangeProperty(FPropertyChangedEvent& PropertyChangedEvent) override;
#endif
};
