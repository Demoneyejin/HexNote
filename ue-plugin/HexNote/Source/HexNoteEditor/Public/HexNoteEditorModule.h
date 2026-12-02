// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "Modules/ModuleInterface.h"
#include "Modules/ModuleManager.h"

class FHexNoteDaemonManager;
class FHexNoteEditorMenus;
class FHexNoteHttpServer;
class FHexNoteLinkResolver;
class SDockTab;
class SHexNoteBrowserHost;
class FSpawnTabArgs;

class HEXNOTEEDITOR_API FHexNoteEditorModule : public IModuleInterface
{
public:
	static const FName HexNoteTabName;

	FHexNoteEditorModule();
	virtual ~FHexNoteEditorModule() override;

	//~ Begin IModuleInterface
	virtual void StartupModule() override;
	virtual void ShutdownModule() override;
	//~ End IModuleInterface

	static bool IsAvailable()
	{
		return FModuleManager::Get().IsModuleLoaded(TEXT("HexNoteEditor"));
	}

	static FHexNoteEditorModule& Get()
	{
		return FModuleManager::GetModuleChecked<FHexNoteEditorModule>(TEXT("HexNoteEditor"));
	}

	/** Opens or focuses the docked HexNote Nomad SDockTab. */
	void OpenHexNoteTab();

	/** Invoked when UHexNoteSettings properties change in Project Settings. */
	void OnSettingsChanged();

	FHexNoteDaemonManager& GetDaemonManager();
	FHexNoteHttpServer& GetHttpServer();
	FHexNoteLinkResolver& GetLinkResolver();

	/** Returns the currently active SHexNoteBrowserHost widget if the HexNote tab is open. */
	TSharedPtr<SHexNoteBrowserHost> GetBrowserHost() const { return ActiveBrowserHost.Pin(); }

private:
	TSharedRef<SDockTab> SpawnHexNoteTab(const FSpawnTabArgs& SpawnTabArgs);

	TUniquePtr<FHexNoteLinkResolver> LinkResolver;
	TUniquePtr<FHexNoteHttpServer> HttpServer;
	TUniquePtr<FHexNoteDaemonManager> DaemonManager;
	TUniquePtr<FHexNoteEditorMenus> EditorMenus;

	TWeakPtr<SHexNoteBrowserHost> ActiveBrowserHost;
	bool bTabSpawnerRegistered = false;
};
