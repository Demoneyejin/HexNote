// Copyright HexNote. All Rights Reserved.

#include "HexNoteEditorMenus.h"

#include "AssetRegistry/AssetData.h"
#include "AssetRegistry/AssetRegistryModule.h"
#include "AssetRegistry/IAssetRegistry.h"
#include "Async/Async.h"
#include "ContentBrowserMenuContexts.h"
#include "EdGraph/EdGraph.h"
#include "EdGraph/EdGraphNode.h"
#include "Editor.h"
#include "Engine/Blueprint.h"
#include "Engine/Selection.h"
#include "Engine/World.h"
#include "Framework/Notifications/NotificationManager.h"
#include "GameFramework/Actor.h"
#include "HAL/PlatformApplicationMisc.h"
#include "LevelEditorMenuContext.h"
#include "LevelEditorViewport.h"
#include "Misc/PackageName.h"
#include "Styling/AppStyle.h"
#include "ToolMenus.h"
#include "Widgets/Notifications/SNotificationList.h"

#include "HexNoteDaemonManager.h"
#include "HexNoteEditorModule.h"
#include "HexNoteLinkResolver.h"
#include "HexNoteSettings.h"
#include "SHexNoteBrowserHost.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteMenus, Log, All);

FHexNoteEditorMenus::FHexNoteEditorMenus()
	: bIsAlive(MakeShared<TAtomic<bool>>(true))
{
}

FHexNoteEditorMenus::~FHexNoteEditorMenus()
{
	Shutdown();
}

void FHexNoteEditorMenus::Startup()
{
	if (bIsAlive.IsValid())
	{
		bIsAlive->Store(true);
	}
	else
	{
		bIsAlive = MakeShared<TAtomic<bool>>(true);
	}

	UToolMenus::RegisterStartupCallback(
		FSimpleMulticastDelegate::FDelegate::CreateRaw(this, &FHexNoteEditorMenus::RegisterMenus));

	// Hook IAssetRegistry::OnAssetRenamed for automated HexNote backlink rename repair
	if (FAssetRegistryModule* AssetRegistryModule = FModuleManager::GetModulePtr<FAssetRegistryModule>(TEXT("AssetRegistry")))
	{
		AssetRenamedHandle = AssetRegistryModule->Get().OnAssetRenamed().AddRaw(this, &FHexNoteEditorMenus::HandleAssetRenamed);
	}
	else
	{
		FAssetRegistryModule& LoadedModule = FModuleManager::LoadModuleChecked<FAssetRegistryModule>(TEXT("AssetRegistry"));
		AssetRenamedHandle = LoadedModule.Get().OnAssetRenamed().AddRaw(this, &FHexNoteEditorMenus::HandleAssetRenamed);
	}
}

void FHexNoteEditorMenus::Shutdown()
{
	if (bIsAlive.IsValid())
	{
		bIsAlive->Store(false);
	}

	UToolMenus::UnRegisterStartupCallback(this);
	if (UToolMenus* ToolMenus = UToolMenus::TryGet())
	{
		ToolMenus->UnregisterOwner(this);
	}

	if (AssetRenamedHandle.IsValid())
	{
		if (FAssetRegistryModule* AssetRegistryModule = FModuleManager::GetModulePtr<FAssetRegistryModule>(TEXT("AssetRegistry")))
		{
			AssetRegistryModule->Get().OnAssetRenamed().Remove(AssetRenamedHandle);
		}
		AssetRenamedHandle.Reset();
	}
}

void FHexNoteEditorMenus::ShowToast(const FString& Message, bool bSuccess)
{
	AsyncTask(ENamedThreads::GameThread, [Message, bSuccess]()
	{
		FNotificationInfo Info(FText::FromString(Message));
		Info.ExpireDuration = 3.5f;
		Info.bFireAndForget = true;
		Info.bUseLargeFont = false;
		if (TSharedPtr<SNotificationItem> Item = FSlateNotificationManager::Get().AddNotification(Info))
		{
			Item->SetCompletionState(bSuccess ? SNotificationItem::CS_Success : SNotificationItem::CS_Fail);
		}
	});
}

void FHexNoteEditorMenus::RegisterMenus()
{
	FToolMenuOwnerScoped OwnerScoped(this);
	UToolMenus* ToolMenus = UToolMenus::Get();
	if (!ToolMenus)
	{
		return;
	}

	// 1. Level Editor Toolbar button
	if (UToolMenu* ToolbarMenu = ToolMenus->ExtendMenu("LevelEditor.LevelEditorToolBar.User"))
	{
		FToolMenuSection& Section = ToolbarMenu->FindOrAddSection("HexNote");
		FToolMenuEntry Entry = FToolMenuEntry::InitToolBarButton(
			"OpenHexNoteTab",
			FUIAction(FExecuteAction::CreateLambda([]()
			{
				if (FHexNoteEditorModule::IsAvailable())
				{
					FHexNoteEditorModule::Get().OpenHexNoteTab();
				}
			})),
			NSLOCTEXT("HexNote", "ToolbarLabel", "HexNote"),
			NSLOCTEXT("HexNote", "ToolbarTooltip", "Open or focus the HexNote Wiki panel"),
			FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"));
		Entry.StyleNameOverride = "CalloutToolbar";
		Section.AddEntry(Entry);
	}

	// 2. Window menu entry
	if (UToolMenu* WindowMenu = ToolMenus->ExtendMenu("LevelEditor.MainMenu.Window"))
	{
		FToolMenuSection& Section = WindowMenu->FindOrAddSection("HexNote");
		Section.AddMenuEntry(
			"WindowOpenHexNote",
			NSLOCTEXT("HexNote", "WindowMenuLabel", "HexNote Wiki"),
			NSLOCTEXT("HexNote", "WindowMenuTooltip", "Open the embedded HexNote documentation panel"),
			FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"),
			FUIAction(FExecuteAction::CreateLambda([]()
			{
				if (FHexNoteEditorModule::IsAvailable())
				{
					FHexNoteEditorModule::Get().OpenHexNoteTab();
				}
			})));
	}

	// 3. Content Browser Asset Context Menu
	if (UToolMenu* AssetMenu = ToolMenus->ExtendMenu("ContentBrowser.AssetContextMenu"))
	{
		FToolMenuSection& Section = AssetMenu->FindOrAddSection("GetAssetActions");
		Section.AddDynamicEntry("HexNoteAssetSubmenu", FNewToolMenuSectionDelegate::CreateLambda(
			[this](FToolMenuSection& InSection)
			{
				const UContentBrowserAssetContextMenuContext* Context = InSection.FindContext<UContentBrowserAssetContextMenuContext>();
				if (!Context || Context->SelectedAssets.Num() == 0)
				{
					return;
				}

				const FAssetData& PrimaryAsset = Context->SelectedAssets[0];
				const FString PkgPath = PrimaryAsset.PackageName.ToString();
				const FString AssetName = PrimaryAsset.AssetName.ToString();
				const FString AssetClass = PrimaryAsset.AssetClassPath.GetAssetName().ToString();

				FHexNoteMenuTarget Target;
				Target.Label = AssetName;
				Target.Uri = FHexNoteLinkResolver::BuildAssetUri(PkgPath);
				Target.RefType = TEXT("asset");
				Target.BacklinkPath = PkgPath;
				Target.StarterMarkdown = FString::Printf(
					TEXT("# %s\n\n**Unreal Asset:** %s (`%s`)\n\n## Overview\n\nDocument purpose, dependencies, and usage notes here.\n"),
					*AssetName,
					*FHexNoteLinkResolver::BuildMarkdownLink(AssetName, Target.Uri),
					*AssetClass);

				PopulateHexNoteSubmenu(InSection, Target);
			}));
	}

	// 4. Content Browser Folder Context Menu
	if (UToolMenu* FolderMenu = ToolMenus->ExtendMenu("ContentBrowser.FolderContextMenu"))
	{
		FToolMenuSection& Section = FolderMenu->FindOrAddSection("PathContextBulkOperations");
		Section.AddDynamicEntry("HexNoteFolderSubmenu", FNewToolMenuSectionDelegate::CreateLambda(
			[this](FToolMenuSection& InSection)
			{
				const UContentBrowserFolderContext* Context = InSection.FindContext<UContentBrowserFolderContext>();
				if (!Context || Context->SelectedPackagePaths.Num() == 0)
				{
					return;
				}

				const FString FolderPath = Context->SelectedPackagePaths[0];
				FString Label = FPackageName::GetShortName(FolderPath);
				if (Label.IsEmpty())
				{
					Label = FolderPath;
				}

				FHexNoteMenuTarget Target;
				Target.Label = Label;
				Target.Uri = FHexNoteLinkResolver::BuildFolderUri(FolderPath);
				Target.RefType = TEXT("folder");
				Target.BacklinkPath = FolderPath;
				Target.StarterMarkdown = FString::Printf(
					TEXT("# %s\n\n**Unreal Folder:** %s\n\n## Contents & Guidelines\n\n"),
					*Label,
					*FHexNoteLinkResolver::BuildMarkdownLink(Label, Target.Uri));

				PopulateHexNoteSubmenu(InSection, Target);
			}));
	}

	// 5. Level Editor / Scene Outliner Actor Context Menu
	if (UToolMenu* ActorMenu = ToolMenus->ExtendMenu("LevelEditor.ActorContextMenu"))
	{
		FToolMenuSection& Section = ActorMenu->FindOrAddSection("ActorGeneral");
		Section.AddDynamicEntry("HexNoteActorSubmenu", FNewToolMenuSectionDelegate::CreateLambda(
			[this](FToolMenuSection& InSection)
			{
				const AActor* TargetActor = nullptr;
				if (const ULevelEditorContextMenuContext* Ctx = InSection.FindContext<ULevelEditorContextMenuContext>())
				{
					TargetActor = Ctx->HitProxyActor.Get();
				}
				if (!TargetActor && GEditor && GEditor->GetSelectedActors())
				{
					TargetActor = GEditor->GetSelectedActors()->GetTop<AActor>();
				}
				if (!TargetActor)
				{
					return;
				}

				const UWorld* World = TargetActor->GetWorld();
				const FString MapPkg = World ? World->GetOutermost()->GetName() : TEXT("/Game/Untitled");
				const FString Label = TargetActor->GetActorLabel();
				const FGuid ActorGuid = TargetActor->GetActorGuid();

				FHexNoteMenuTarget Target;
				Target.Label = Label;
				Target.Uri = FHexNoteLinkResolver::BuildActorUri(MapPkg, ActorGuid, Label);
				Target.RefType = TEXT("actor");
				Target.BacklinkPath = MapPkg;
				Target.BacklinkGuid = ActorGuid.ToString(EGuidFormats::Digits);
				Target.StarterMarkdown = FString::Printf(
					TEXT("# %s\n\n**Level Actor:** %s (`%s` in `%s`)\n\n## Notes\n\n"),
					*Label,
					*FHexNoteLinkResolver::BuildMarkdownLink(Label, Target.Uri),
					TargetActor->GetClass() ? *TargetActor->GetClass()->GetName() : TEXT("Actor"),
					*MapPkg);

				PopulateHexNoteSubmenu(InSection, Target);
			}));
	}

	// 6. Graph Editor Node Context Menu (covers Blueprint, BehaviorTree, Material, StateTree, AnimGraph, etc.)
	if (UToolMenu* NodeMenu = ToolMenus->ExtendMenu("GraphEditor.GraphNodeContextMenu.EdGraphNode"))
	{
		FToolMenuSection& Section = NodeMenu->FindOrAddSection("EdGraphSchemaNodeActions");
		Section.AddDynamicEntry("HexNoteGraphNodeSubmenu", FNewToolMenuSectionDelegate::CreateLambda(
			[this](FToolMenuSection& InSection)
			{
				const UGraphNodeContextMenuContext* Ctx = InSection.FindContext<UGraphNodeContextMenuContext>();
				if (!Ctx || !Ctx->Node || !Ctx->Graph)
				{
					return;
				}

				const UObject* OwnerAsset = Ctx->Blueprint.Get();
				if (!OwnerAsset)
				{
					OwnerAsset = Ctx->Graph->GetOutermostObject();
				}
				if (!OwnerAsset)
				{
					return;
				}

				const FString AssetPkg = OwnerAsset->GetOutermost()->GetName();
				const FString GraphName = Ctx->Graph->GetName();
				const FGuid NodeGuid = Ctx->Node->NodeGuid;
				FString NodeTitle = Ctx->Node->GetNodeTitle(ENodeTitleType::ListView).ToString();
				NodeTitle.ReplaceInline(TEXT("\r"), TEXT(" "));
				NodeTitle.ReplaceInline(TEXT("\n"), TEXT(" "));
				NodeTitle = NodeTitle.TrimStartAndEnd();
				if (NodeTitle.IsEmpty())
				{
					NodeTitle = Ctx->Node->GetName();
				}

				const FString Label = FString::Printf(TEXT("%s :: %s"), *FPackageName::GetShortName(AssetPkg), *NodeTitle);

				FHexNoteMenuTarget Target;
				Target.Label = Label;
				Target.Uri = FHexNoteLinkResolver::BuildBpNodeUri(AssetPkg, GraphName, NodeGuid);
				Target.RefType = TEXT("bp-node");
				Target.BacklinkPath = AssetPkg;
				Target.BacklinkGuid = NodeGuid.ToString(EGuidFormats::Digits);
				Target.StarterMarkdown = FString::Printf(
					TEXT("# %s\n\n**Graph Node:** %s (Graph: `%s`)\n\n## Behavior\n\n"),
					*NodeTitle,
					*FHexNoteLinkResolver::BuildMarkdownLink(Label, Target.Uri),
					*GraphName);

				PopulateHexNoteSubmenu(InSection, Target);
			}));
	}

	// 7. Level Viewport Camera & Settings menus ("Copy Camera Bookmark to HexNote")
	auto AddViewportCameraBookmarkEntries = [this](const FName MenuName)
	{
		if (UToolMenu* ViewportMenu = UToolMenus::Get()->ExtendMenu(MenuName))
		{
			FToolMenuSection& Section = ViewportMenu->FindOrAddSection("HexNoteCamera", NSLOCTEXT("HexNote", "ViewportSection", "HexNote"));
			Section.AddMenuEntry(
				"HexNoteCopyCameraBookmark",
				NSLOCTEXT("HexNote", "CopyCameraBookmark", "Copy Camera Bookmark to HexNote"),
				NSLOCTEXT("HexNote", "CopyCameraBookmarkTooltip", "Copy the current viewport camera position as a ue://camera Markdown link"),
				FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"),
				FUIAction(FExecuteAction::CreateRaw(this, &FHexNoteEditorMenus::ExecuteCopyCameraBookmark, false)));

			Section.AddMenuEntry(
				"HexNoteInsertCameraBookmark",
				NSLOCTEXT("HexNote", "InsertCameraBookmark", "Insert Camera Bookmark into HexNote"),
				NSLOCTEXT("HexNote", "InsertCameraBookmarkTooltip", "Insert the current viewport camera bookmark into the active HexNote page"),
				FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"),
				FUIAction(FExecuteAction::CreateRaw(this, &FHexNoteEditorMenus::ExecuteCopyCameraBookmark, true)));
		}
	};

	AddViewportCameraBookmarkEntries("LevelEditor.LevelViewportToolBar.Camera");
	AddViewportCameraBookmarkEntries("LevelEditor.ViewportToolbar.Settings");
	AddViewportCameraBookmarkEntries("LevelEditor.LevelViewportToolBar.Options");
}

void FHexNoteEditorMenus::PopulateHexNoteSubmenu(FToolMenuSection& Section, const FHexNoteMenuTarget& Target)
{
	Section.AddSubMenu(
		"HexNoteSubMenu",
		NSLOCTEXT("HexNote", "SubMenuLabel", "HexNote"),
		NSLOCTEXT("HexNote", "SubMenuTooltip", "Link or document this Unreal item in HexNote"),
		FNewToolMenuDelegate::CreateLambda([this, Target](UToolMenu* SubMenu)
		{
			FToolMenuSection& SubSection = SubMenu->AddSection("HexNoteActions", NSLOCTEXT("HexNote", "ActionsHeader", "HexNote Wiki"));

			SubSection.AddMenuEntry(
				"HexNoteCopyMarkdown",
				NSLOCTEXT("HexNote", "CopyMarkdown", "Copy Markdown Link"),
				NSLOCTEXT("HexNote", "CopyMarkdownTooltip", "Copy a portable [Label](ue://...) Markdown link to the clipboard"),
				FSlateIcon(FAppStyle::GetAppStyleSetName(), "GenericCommands.Copy"),
				FUIAction(FExecuteAction::CreateLambda([this, Target]()
				{
					ExecuteCopyMarkdownLink(Target);
				})));

			SubSection.AddMenuEntry(
				"HexNoteInsertRef",
				NSLOCTEXT("HexNote", "InsertRef", "Insert Reference into Active Page"),
				NSLOCTEXT("HexNote", "InsertRefTooltip", "Insert this Unreal link at the cursor in the active HexNote document"),
				FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Plus"),
				FUIAction(FExecuteAction::CreateLambda([this, Target]()
				{
					ExecuteInsertReference(Target);
				})));

			SubSection.AddMenuEntry(
				"HexNoteCreateDoc",
				NSLOCTEXT("HexNote", "CreateDoc", "Create Doc for This Item"),
				NSLOCTEXT("HexNote", "CreateDocTooltip", "Create a new HexNote draft document pre-populated with a link to this item"),
				FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"),
				FUIAction(FExecuteAction::CreateLambda([this, Target]()
				{
					ExecuteCreateDocForItem(Target);
				})));

			const UHexNoteSettings* Settings = UHexNoteSettings::Get();
			if (!Settings || Settings->bShowBacklinksInContextMenu)
			{
				SubSection.AddMenuEntry(
					"HexNoteOpenBacklinks",
					NSLOCTEXT("HexNote", "OpenLinkedDocs", "Open Linked Docs"),
					NSLOCTEXT("HexNote", "OpenLinkedDocsTooltip", "Find and open HexNote documents that reference this item"),
					FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Search"),
					FUIAction(FExecuteAction::CreateLambda([this, Target]()
					{
						ExecuteOpenLinkedDocs(Target);
					})));
			}
		}),
		/*bInOpenSubMenuOnClick=*/false,
		FSlateIcon(FAppStyle::GetAppStyleSetName(), "Icons.Documentation"));
}

void FHexNoteEditorMenus::ExecuteCopyMarkdownLink(const FHexNoteMenuTarget& Target)
{
	const FString Markdown = FHexNoteLinkResolver::BuildMarkdownLink(Target.Label, Target.Uri);
	FPlatformApplicationMisc::ClipboardCopy(*Markdown);
	ShowToast(FString::Printf(TEXT("Copied HexNote link: %s"), *Target.Label), true);
}

void FHexNoteEditorMenus::ExecuteInsertReference(const FHexNoteMenuTarget& Target)
{
	if (!FHexNoteEditorModule::IsAvailable())
	{
		return;
	}

	const FString Markdown = FHexNoteLinkResolver::BuildMarkdownLink(Target.Label, Target.Uri);
	FHexNoteEditorModule& Module = FHexNoteEditorModule::Get();
	Module.OpenHexNoteTab();

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	Module.GetDaemonManager().InsertRef(Target.Uri, Target.Label, Markdown, Target.RefType,
		[AliveGuard, Target](bool bOk, FString Error)
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return;
			}
			if (bOk)
			{
				ShowToast(FString::Printf(TEXT("Inserted '%s' into HexNote"), *Target.Label), true);
			}
			else
			{
				// Fallback: try injecting directly into the open Slate SWebBrowser host
				AsyncTask(ENamedThreads::GameThread, [Target, Error]()
				{
					if (FHexNoteEditorModule::IsAvailable())
					{
						if (TSharedPtr<SHexNoteBrowserHost> Host = FHexNoteEditorModule::Get().GetBrowserHost())
						{
							FHexNoteDroppedRef Ref;
							Ref.Label = Target.Label;
							Ref.Uri = Target.Uri;
							Ref.RefType = Target.RefType;
							Host->InsertRefs({ Ref });
							ShowToast(FString::Printf(TEXT("Inserted '%s' into HexNote"), *Target.Label), true);
							return;
						}
					}
					ShowToast(FString::Printf(TEXT("Failed to insert HexNote reference: %s"), *Error), false);
				});
			}
		});
}

void FHexNoteEditorMenus::ExecuteCreateDocForItem(const FHexNoteMenuTarget& Target)
{
	if (!FHexNoteEditorModule::IsAvailable())
	{
		return;
	}

	FHexNoteEditorModule& Module = FHexNoteEditorModule::Get();
	Module.OpenHexNoteTab();

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	Module.GetDaemonManager().CreateDocForRef(Target.Label, FString(), Target.StarterMarkdown,
		[AliveGuard, Target](bool bOk, FString DocId, FString Error)
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return;
			}
			if (bOk)
			{
				ShowToast(FString::Printf(TEXT("Created HexNote draft doc: %s"), *Target.Label), true);
				if (!DocId.IsEmpty() && FHexNoteEditorModule::IsAvailable())
				{
					FHexNoteEditorModule::Get().GetDaemonManager().OpenDoc(DocId, FString(), FString(), nullptr);
				}
			}
			else
			{
				ShowToast(FString::Printf(TEXT("Failed to create HexNote doc: %s"), *Error), false);
			}
		});
}

void FHexNoteEditorMenus::ExecuteOpenLinkedDocs(const FHexNoteMenuTarget& Target)
{
	if (!FHexNoteEditorModule::IsAvailable())
	{
		return;
	}

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	FHexNoteEditorModule::Get().GetDaemonManager().QueryBacklinks(Target.BacklinkPath, Target.BacklinkGuid,
		[this, AliveGuard, Target](bool bOk, TArray<FHexNoteBacklink> Backlinks)
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return;
			}

			AsyncTask(ENamedThreads::GameThread, [this, AliveGuard, Target, bOk, Backlinks = MoveTemp(Backlinks)]()
			{
				if (!AliveGuard.IsValid() || !AliveGuard->Load() || !FHexNoteEditorModule::IsAvailable())
				{
					return;
				}

				if (!bOk)
				{
					ShowToast(TEXT("HexNote daemon is offline — open the HexNote tab to connect."), false);
					return;
				}

				if (Backlinks.Num() == 0)
				{
					FNotificationInfo Info(FText::FromString(
						FString::Printf(TEXT("No HexNote docs link to '%s' yet."), *Target.Label)));
					Info.bFireAndForget = false;
					Info.ExpireDuration = 6.0f;

					TSharedPtr<TWeakPtr<SNotificationItem>> WeakNotifHolder = MakeShared<TWeakPtr<SNotificationItem>>();
					Info.ButtonDetails.Add(FNotificationButtonInfo(
						NSLOCTEXT("HexNote", "CreateDocNow", "Create Doc"),
						NSLOCTEXT("HexNote", "CreateDocNowTip", "Create a new HexNote draft for this item"),
						FSimpleDelegate::CreateLambda([this, AliveGuard, Target, WeakNotifHolder]()
						{
							if (TSharedPtr<SNotificationItem> Pinned = WeakNotifHolder->Pin())
							{
								Pinned->SetExpireDuration(0.0f);
								Pinned->ExpireAndFadeout();
							}
							if (AliveGuard.IsValid() && AliveGuard->Load())
							{
								ExecuteCreateDocForItem(Target);
							}
						})));
					Info.ButtonDetails.Add(FNotificationButtonInfo(
						NSLOCTEXT("HexNote", "DismissToast", "Dismiss"),
						FText::GetEmpty(),
						FSimpleDelegate::CreateLambda([WeakNotifHolder]()
						{
							if (TSharedPtr<SNotificationItem> Pinned = WeakNotifHolder->Pin())
							{
								Pinned->SetExpireDuration(0.0f);
								Pinned->ExpireAndFadeout();
							}
						})));

					if (TSharedPtr<SNotificationItem> NotifPtr = FSlateNotificationManager::Get().AddNotification(Info))
					{
						*WeakNotifHolder = NotifPtr;
						NotifPtr->SetCompletionState(SNotificationItem::CS_None);
					}
					return;
				}

				FHexNoteEditorModule& Module = FHexNoteEditorModule::Get();
				Module.OpenHexNoteTab();

				// Open the first linked doc immediately
				const FHexNoteBacklink& First = Backlinks[0];
				Module.GetDaemonManager().OpenDoc(First.DocumentId, First.DriveFileId, FString(), nullptr);

				if (Backlinks.Num() == 1)
				{
					ShowToast(FString::Printf(TEXT("Opened linked HexNote doc: %s"), *First.Title), true);
					return;
				}

				// If multiple docs link to this item, show a notification with buttons to jump to any of them
				FNotificationInfo Info(FText::FromString(
					FString::Printf(TEXT("%d HexNote docs link to '%s' (opened '%s'):"), Backlinks.Num(), *Target.Label, *First.Title)));
				Info.bFireAndForget = false;
				Info.ExpireDuration = 10.0f;

				const int32 MaxButtons = FMath::Min(Backlinks.Num(), 4);
				for (int32 i = 0; i < MaxButtons; ++i)
				{
					const FHexNoteBacklink Link = Backlinks[i];
					Info.ButtonDetails.Add(FNotificationButtonInfo(
						FText::FromString(Link.Title.IsEmpty() ? Link.DocumentId : Link.Title),
						FText::FromString(Link.RawUri),
						FSimpleDelegate::CreateLambda([Link]()
						{
							if (FHexNoteEditorModule::IsAvailable())
							{
								FHexNoteEditorModule::Get().OpenHexNoteTab();
								FHexNoteEditorModule::Get().GetDaemonManager().OpenDoc(Link.DocumentId, Link.DriveFileId, FString(), nullptr);
							}
						})));
				}

				if (TSharedPtr<SNotificationItem> Notif = FSlateNotificationManager::Get().AddNotification(Info))
				{
					Notif->SetCompletionState(SNotificationItem::CS_Success);
					Notif->ExpireAndFadeout();
				}
			});
		});
}

void FHexNoteEditorMenus::ExecuteCopyCameraBookmark(bool bAlsoInsertIntoHexNote)
{
	if (!GEditor)
	{
		return;
	}

	FLevelEditorViewportClient* ViewportClient = GCurrentLevelEditingViewportClient;
	if (!ViewportClient || !ViewportClient->IsPerspective())
	{
		for (FLevelEditorViewportClient* Client : GEditor->GetLevelViewportClients())
		{
			if (Client && Client->IsPerspective())
			{
				ViewportClient = Client;
				break;
			}
		}
	}

	if (!ViewportClient)
	{
		ShowToast(TEXT("No active perspective viewport found for camera bookmark."), false);
		return;
	}

	UWorld* World = ViewportClient->GetWorld();
	if (!World)
	{
		World = GEditor->GetEditorWorldContext().World();
	}
	const FString MapPkg = World ? World->GetOutermost()->GetName() : TEXT("/Game/Untitled");
	const FString MapShortName = FPackageName::GetShortName(MapPkg);
	const FVector Loc = ViewportClient->GetViewLocation();
	const FRotator Rot = ViewportClient->GetViewRotation();

	const FString Uri = FHexNoteLinkResolver::BuildCameraUri(MapPkg, Loc, Rot);
	const FString Label = FString::Printf(TEXT("Camera: %s"), *MapShortName);
	const FString Markdown = FHexNoteLinkResolver::BuildMarkdownLink(Label, Uri);

	FPlatformApplicationMisc::ClipboardCopy(*Markdown);

	if (bAlsoInsertIntoHexNote)
	{
		FHexNoteMenuTarget Target;
		Target.Label = Label;
		Target.Uri = Uri;
		Target.RefType = TEXT("camera");
		ExecuteInsertReference(Target);
	}
	else
	{
		ShowToast(FString::Printf(TEXT("Copied Camera Bookmark: %s"), *Label), true);
	}
}

void FHexNoteEditorMenus::HandleAssetRenamed(const FAssetData& NewAssetData, const FString& OldObjectPath)
{
	if (!FHexNoteEditorModule::IsAvailable())
	{
		return;
	}

	const FString OldPkgPath = FHexNoteLinkResolver::NormalizePackagePath(OldObjectPath);
	const FString NewPkgPath = NewAssetData.PackageName.ToString();

	if (OldPkgPath.IsEmpty() || NewPkgPath.IsEmpty()
		|| OldPkgPath.Equals(NewPkgPath, ESearchCase::IgnoreCase)
		|| !OldPkgPath.StartsWith(TEXT("/Game/"), ESearchCase::IgnoreCase))
	{
		return;
	}

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	FHexNoteEditorModule::Get().GetDaemonManager().QueryBacklinks(OldPkgPath, FString(),
		[AliveGuard, OldPkgPath, NewPkgPath](bool bOk, TArray<FHexNoteBacklink> Backlinks)
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load() || !bOk || Backlinks.Num() == 0)
			{
				return;
			}

			const int32 NumDocs = Backlinks.Num();
			const FString OldShort = FPackageName::GetShortName(OldPkgPath);
			const FString NewShort = FPackageName::GetShortName(NewPkgPath);

			AsyncTask(ENamedThreads::GameThread, [AliveGuard, OldPkgPath, NewPkgPath, OldShort, NewShort, NumDocs]()
			{
				if (!AliveGuard.IsValid() || !AliveGuard->Load())
				{
					return;
				}

				TSharedPtr<TWeakPtr<SNotificationItem>> WeakNotifHolder = MakeShared<TWeakPtr<SNotificationItem>>();

				FNotificationInfo Info(FText::FromString(FString::Printf(
					TEXT("HexNote: %d doc(s) link to renamed asset '%s' -> '%s'"),
					NumDocs, *OldShort, *NewShort)));
				Info.bFireAndForget = false;
				Info.FadeOutDuration = 0.5f;
				Info.ExpireDuration = 12.0f;

				Info.ButtonDetails.Add(FNotificationButtonInfo(
					NSLOCTEXT("HexNote", "UpdateHexNoteLinks", "Update HexNote Links"),
					NSLOCTEXT("HexNote", "UpdateHexNoteLinksTip", "Rewrite matching ue:// links across HexNote docs to the new path"),
					FSimpleDelegate::CreateLambda([AliveGuard, OldPkgPath, NewPkgPath, WeakNotifHolder]()
					{
						if (TSharedPtr<SNotificationItem> Pinned = WeakNotifHolder->Pin())
						{
							Pinned->SetText(NSLOCTEXT("HexNote", "UpdatingLinks", "Updating HexNote links..."));
						}
						if (!FHexNoteEditorModule::IsAvailable())
						{
							return;
						}
						FHexNoteEditorModule::Get().GetDaemonManager().RewriteRef(OldPkgPath, NewPkgPath,
							[AliveGuard, WeakNotifHolder](bool bRewriteOk, TArray<FString> UpdatedIds, FString Error)
							{
								if (!AliveGuard.IsValid() || !AliveGuard->Load())
								{
									return;
								}
								AsyncTask(ENamedThreads::GameThread, [WeakNotifHolder, bRewriteOk, Count = UpdatedIds.Num(), Error]()
								{
									if (TSharedPtr<SNotificationItem> Pinned = WeakNotifHolder->Pin())
									{
										if (bRewriteOk)
										{
											Pinned->SetText(FText::FromString(FString::Printf(TEXT("Updated %d HexNote doc(s)."), Count)));
											Pinned->SetCompletionState(SNotificationItem::CS_Success);
										}
										else
										{
											Pinned->SetText(FText::FromString(FString::Printf(TEXT("Failed to update HexNote links: %s"), *Error)));
											Pinned->SetCompletionState(SNotificationItem::CS_Fail);
										}
										Pinned->SetExpireDuration(2.5f);
										Pinned->ExpireAndFadeout();
									}
								});
							});
					})));

				Info.ButtonDetails.Add(FNotificationButtonInfo(
					NSLOCTEXT("HexNote", "DismissRenameToast", "Dismiss"),
					FText::GetEmpty(),
					FSimpleDelegate::CreateLambda([WeakNotifHolder]()
					{
						if (TSharedPtr<SNotificationItem> Pinned = WeakNotifHolder->Pin())
						{
							Pinned->SetCompletionState(SNotificationItem::CS_None);
							Pinned->SetExpireDuration(0.0f);
							Pinned->ExpireAndFadeout();
						}
					})));

				if (TSharedPtr<SNotificationItem> Notification = FSlateNotificationManager::Get().AddNotification(Info))
				{
					*WeakNotifHolder = Notification;
					Notification->SetCompletionState(SNotificationItem::CS_Pending);
				}
			});
		});
}
