// Copyright HexNote. All Rights Reserved.

#include "HexNoteEditorModule.h"

#include "Framework/Application/SlateApplication.h"
#include "Framework/Docking/TabManager.h"
#include "Styling/AppStyle.h"
#include "Widgets/Docking/SDockTab.h"
#include "WorkspaceMenuStructure.h"
#include "WorkspaceMenuStructureModule.h"

#include "HexNoteDaemonManager.h"
#include "HexNoteEditorMenus.h"
#include "HexNoteHttpServer.h"
#include "HexNoteLinkResolver.h"
#include "SHexNoteBrowserHost.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteModule, Log, All);

const FName FHexNoteEditorModule::HexNoteTabName(TEXT("HexNoteTab"));

FHexNoteEditorModule::FHexNoteEditorModule() = default;
FHexNoteEditorModule::~FHexNoteEditorModule() = default;

void FHexNoteEditorModule::StartupModule()
{
	if (IsRunningCommandlet() || !FSlateApplication::IsInitialized())
	{
		UE_LOG(LogHexNoteModule, Log, TEXT("HexNoteEditor skipping initialization in commandlet or non-Slate mode."));
		return;
	}

	LinkResolver = MakeUnique<FHexNoteLinkResolver>();
	DaemonManager = MakeUnique<FHexNoteDaemonManager>();
	HttpServer = MakeUnique<FHexNoteHttpServer>(LinkResolver.Get());
	EditorMenus = MakeUnique<FHexNoteEditorMenus>();

	// Start localhost-only UE HTTP bridge and publish %APPDATA%/HexNote/ue_instances/<hash>.json
	if (HttpServer->Start())
	{
		DaemonManager->RegisterUEInstance(HttpServer->GetPort(), HttpServer->GetToken());
	}

	// Register docked Nomad Tab spawner
	FGlobalTabmanager::Get()->RegisterNomadTabSpawner(
		HexNoteTabName,
		FOnSpawnTab::CreateRaw(this, &FHexNoteEditorModule::SpawnHexNoteTab))
		.SetDisplayName(NSLOCTEXT("HexNote", "TabTitle", "HexNote"))
		.SetTooltipText(NSLOCTEXT("HexNote", "TabTooltip", "Open the embedded HexNote Unreal Wiki panel"))
		.SetGroup(WorkspaceMenu::GetMenuStructure().GetToolsCategory())
		.SetIcon(FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"));
	bTabSpawnerRegistered = true;

	// Register UE 5.9 ToolMenus & AssetRegistry rename hook
	EditorMenus->Startup();

	UE_LOG(LogHexNoteModule, Log, TEXT("HexNoteEditor module started."));
}

void FHexNoteEditorModule::ShutdownModule()
{
	if (EditorMenus.IsValid())
	{
		EditorMenus->Shutdown();
		EditorMenus.Reset();
	}

	if (bTabSpawnerRegistered && FSlateApplication::IsInitialized())
	{
		FGlobalTabmanager::Get()->UnregisterNomadTabSpawner(HexNoteTabName);
	}
	bTabSpawnerRegistered = false;
	ActiveBrowserHost.Reset();

	if (DaemonManager.IsValid())
	{
		DaemonManager->Shutdown();
		DaemonManager.Reset();
	}

	if (HttpServer.IsValid())
	{
		HttpServer->Stop();
		HttpServer.Reset();
	}

	if (LinkResolver.IsValid())
	{
		LinkResolver->ClearPinnedWorldPartitionRefs();
		LinkResolver.Reset();
	}

	UE_LOG(LogHexNoteModule, Log, TEXT("HexNoteEditor module shut down cleanly."));
}

void FHexNoteEditorModule::OpenHexNoteTab()
{
	FGlobalTabmanager::Get()->TryInvokeTab(HexNoteTabName);
}

void FHexNoteEditorModule::OnSettingsChanged()
{
	if (DaemonManager.IsValid())
	{
		DaemonManager->RefreshUEInstanceRegistration();
	}
	if (TSharedPtr<SHexNoteBrowserHost> Host = ActiveBrowserHost.Pin())
	{
		Host->ConnectAndLoad();
	}
}

FHexNoteDaemonManager& FHexNoteEditorModule::GetDaemonManager()
{
	check(DaemonManager.IsValid());
	return *DaemonManager;
}

FHexNoteHttpServer& FHexNoteEditorModule::GetHttpServer()
{
	check(HttpServer.IsValid());
	return *HttpServer;
}

FHexNoteLinkResolver& FHexNoteEditorModule::GetLinkResolver()
{
	check(LinkResolver.IsValid());
	return *LinkResolver;
}

TSharedRef<SDockTab> FHexNoteEditorModule::SpawnHexNoteTab(const FSpawnTabArgs& /*SpawnTabArgs*/)
{
	TSharedRef<SHexNoteBrowserHost> BrowserHost = SNew(SHexNoteBrowserHost);
	ActiveBrowserHost = BrowserHost;

	return SNew(SDockTab)
		.TabRole(ETabRole::NomadTab)
		[
			BrowserHost
		];
}

IMPLEMENT_MODULE(FHexNoteEditorModule, HexNoteEditor)
