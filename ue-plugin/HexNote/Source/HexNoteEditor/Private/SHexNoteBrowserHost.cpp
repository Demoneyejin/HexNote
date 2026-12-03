// Copyright HexNote. All Rights Reserved.

#include "SHexNoteBrowserHost.h"

#include "AssetRegistry/AssetData.h"
#include "Dom/JsonObject.h"
#include "Dom/JsonValue.h"
#include "DragAndDrop/ActorDragDropOp.h"
#include "DragAndDrop/AssetDragDropOp.h"
#include "DragAndDrop/CompositeDragDropOp.h"
#include "GameFramework/Actor.h"
#include "HAL/PlatformProcess.h"
#include "ISettingsModule.h"
#include "Misc/PackageName.h"
#include "Modules/ModuleManager.h"
#include "SWebBrowser.h"
#include "WebBrowserModule.h"
#include "Serialization/JsonSerializer.h"
#include "Serialization/JsonWriter.h"
#include "Styling/AppStyle.h"
#include "UObject/Package.h"
#include "Widgets/Input/SButton.h"
#include "Widgets/Layout/SBorder.h"
#include "Widgets/Layout/SBox.h"
#include "Widgets/Layout/SSpacer.h"
#include "Widgets/SBoxPanel.h"
#include "Widgets/SOverlay.h"
#include "Widgets/Text/STextBlock.h"

#include "HexNoteDaemonManager.h"
#include "HexNoteEditorModule.h"
#include "HexNoteLinkResolver.h"
#include "HexNoteWebBridge.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteBrowser, Log, All);

void SHexNoteBrowserHost::Construct(const FArguments& InArgs)
{
	bIsAlive = MakeShared<TAtomic<bool>>(true);
	StatusMessage = TEXT("Connecting to HexNote daemon...");
	bShowFallback = true;
	bIsConnecting = true;
	bIsDragOver = false;

	// Create GC-safe bridge UObject held by TStrongObjectPtr for the widget's lifetime
	WebBridge.Reset(NewObject<UHexNoteWebBridge>(GetTransientPackage()));

	// SWebBrowserView only creates its CEF window if the WebBrowser module is
	// ALREADY loaded (it checks IWebBrowserModule::IsAvailable() and does not
	// force a load, expecting the WebBrowserWidget plugin to have done so). Linking
	// against the module doesn't run its StartupModule, so without this the widget
	// is built with no browser window, LoadURL is a silent no-op and the panel
	// sits on "Loading HexNote UI..." forever. Same call WebBrowserWidgetModule makes.
	bWebModuleAvailable = IWebBrowserModule::Get().IsWebModuleAvailable();

	SAssignNew(WebBrowser, SWebBrowser)
		.InitialURL(TEXT("about:blank"))
		.ShowControls(false)
		.ShowAddressBar(false)
		.ShowErrorMessage(true)
		.SupportsTransparency(false)
		.ShowInitialThrobber(false)
		.BackgroundColor(FColor(26, 26, 26, 255))
		.JSBindingsInMainFrameOnly(true)
		.OnLoadStarted(this, &SHexNoteBrowserHost::HandleLoadStarted)
		.OnLoadCompleted(this, &SHexNoteBrowserHost::HandleLoadCompleted)
		.OnLoadError(this, &SHexNoteBrowserHost::HandleLoadError)
		.OnBeforePopup(this, &SHexNoteBrowserHost::HandleBeforePopup);

	if (WebBrowser.IsValid() && WebBridge.IsValid())
	{
		WebBrowser->BindUObject(TEXT("hexnote"), WebBridge.Get(), /*bIsPermanent=*/true);
	}

	ChildSlot
	[
		SNew(SVerticalBox)

		// Compact Slate header bar (reload, settings, connection indicator)
		+ SVerticalBox::Slot()
		.AutoHeight()
		[
			SNew(SBorder)
			.BorderImage(FAppStyle::GetBrush("ToolPanel.GroupBorder"))
			.Padding(FMargin(8.0f, 4.0f))
			[
				SNew(SHorizontalBox)

				+ SHorizontalBox::Slot()
				.AutoWidth()
				.VAlign(VAlign_Center)
				[
					SNew(STextBlock)
					.Text(this, &SHexNoteBrowserHost::GetHeaderStatusText)
					.ColorAndOpacity(FSlateColor::UseSubduedForeground())
				]

				+ SHorizontalBox::Slot()
				.FillWidth(1.0f)
				[
					SNew(SSpacer)
				]

				+ SHorizontalBox::Slot()
				.AutoWidth()
				.Padding(FMargin(4.0f, 0.0f))
				[
					SNew(SButton)
					.ButtonStyle(FAppStyle::Get(), "SimpleButton")
					.ToolTipText(NSLOCTEXT("HexNote", "ReloadTooltip", "Reconnect and reload HexNote"))
					.OnClicked(this, &SHexNoteBrowserHost::HandleRetryClicked)
					[
						SNew(STextBlock)
						.Text(NSLOCTEXT("HexNote", "ReloadLabel", "Reload"))
					]
				]

				+ SHorizontalBox::Slot()
				.AutoWidth()
				.Padding(FMargin(4.0f, 0.0f, 0.0f, 0.0f))
				[
					SNew(SButton)
					.ButtonStyle(FAppStyle::Get(), "SimpleButton")
					.ToolTipText(NSLOCTEXT("HexNote", "SettingsTooltip", "Open HexNote Plugin Settings"))
					.OnClicked(this, &SHexNoteBrowserHost::HandleOpenSettingsClicked)
					[
						SNew(STextBlock)
						.Text(NSLOCTEXT("HexNote", "SettingsLabel", "Settings"))
					]
				]
			]
		]

		// Main browser + fallback banner + drag-drop indicator overlay
		+ SVerticalBox::Slot()
		.FillHeight(1.0f)
		[
			SNew(SOverlay)

			+ SOverlay::Slot()
			[
				WebBrowser.ToSharedRef()
			]

			// Fallback / Retry Banner Overlay
			+ SOverlay::Slot()
			[
				SNew(SBorder)
				.Visibility(this, &SHexNoteBrowserHost::GetFallbackVisibility)
				.BorderImage(FAppStyle::GetBrush("WhiteBrush"))
				.BorderBackgroundColor(FLinearColor(0.04f, 0.04f, 0.045f, 0.96f))
				.HAlign(HAlign_Center)
				.VAlign(VAlign_Center)
				.Padding(FMargin(24.0f))
				[
					SNew(SBox)
					.MaxDesiredWidth(460.0f)
					[
						SNew(SVerticalBox)

						+ SVerticalBox::Slot()
						.AutoHeight()
						.HAlign(HAlign_Center)
						.Padding(FMargin(0.0f, 0.0f, 0.0f, 8.0f))
						[
							SNew(STextBlock)
							.Text(NSLOCTEXT("HexNote", "FallbackTitle", "HexNote Wiki"))
							.Font(FCoreStyle::GetDefaultFontStyle("Bold", 15))
							.ColorAndOpacity(FLinearColor::White)
						]

						+ SVerticalBox::Slot()
						.AutoHeight()
						.HAlign(HAlign_Center)
						.Padding(FMargin(0.0f, 0.0f, 0.0f, 16.0f))
						[
							SNew(STextBlock)
							.Text(this, &SHexNoteBrowserHost::GetStatusBannerText)
							.AutoWrapText(true)
							.Justification(ETextJustify::Center)
							.ColorAndOpacity(FLinearColor(0.75f, 0.78f, 0.82f, 1.0f))
						]

						+ SVerticalBox::Slot()
						.AutoHeight()
						.HAlign(HAlign_Center)
						[
							SNew(SHorizontalBox)

							+ SHorizontalBox::Slot()
							.AutoWidth()
							.Padding(FMargin(4.0f, 0.0f))
							[
								SNew(SButton)
								.ButtonStyle(FAppStyle::Get(), "PrimaryButton")
								.OnClicked(this, &SHexNoteBrowserHost::HandleRetryClicked)
								[
									SNew(STextBlock)
									.Text(NSLOCTEXT("HexNote", "RetryStartDaemon", "Retry / Start Daemon"))
								]
							]

							+ SHorizontalBox::Slot()
							.AutoWidth()
							.Padding(FMargin(4.0f, 0.0f))
							[
								SNew(SButton)
								.OnClicked(this, &SHexNoteBrowserHost::HandleOpenSettingsClicked)
								[
									SNew(STextBlock)
									.Text(NSLOCTEXT("HexNote", "OpenPluginSettings", "Open Plugin Settings"))
								]
							]
						]
					]
				]
			]

			// Drag-and-Drop visual indicator overlay
			+ SOverlay::Slot()
			[
				SNew(SBorder)
				.Visibility(this, &SHexNoteBrowserHost::GetDropOverlayVisibility)
				.BorderImage(FAppStyle::GetBrush("WhiteBrush"))
				.BorderBackgroundColor(FLinearColor(0.0f, 0.44f, 0.88f, 0.22f))
				.HAlign(HAlign_Center)
				.VAlign(VAlign_Center)
				[
					SNew(SBorder)
					.BorderImage(FAppStyle::GetBrush("ToolPanel.DarkGroupBorder"))
					.Padding(FMargin(20.0f, 12.0f))
					[
						SNew(STextBlock)
						.Text(NSLOCTEXT("HexNote", "DropPrompt", "Drop to insert Unreal reference into HexNote"))
						.Font(FCoreStyle::GetDefaultFontStyle("Bold", 12))
						.ColorAndOpacity(FLinearColor::White)
					]
				]
			]
		]
	];

	ConnectAndLoad();
}

SHexNoteBrowserHost::~SHexNoteBrowserHost()
{
	if (bIsAlive.IsValid())
	{
		bIsAlive->Store(false);
	}

	if (WebBrowser.IsValid() && WebBridge.IsValid())
	{
		WebBrowser->UnbindUObject(TEXT("hexnote"), WebBridge.Get(), /*bIsPermanent=*/true);
	}

	WebBridge.Reset();
	WebBrowser.Reset();
}

void SHexNoteBrowserHost::ConnectAndLoad()
{
	if (!FHexNoteEditorModule::IsAvailable())
	{
		bIsConnecting = false;
		bShowFallback = true;
		StatusMessage = TEXT("HexNoteEditor module is not initialized.");
		return;
	}

	if (!bWebModuleAvailable)
	{
		bIsConnecting = false;
		bShowFallback = true;
		StatusMessage = TEXT("Unreal's embedded web browser (CEF) is not available in this editor, so HexNote can't be shown here. Check the Output Log (LogWebBrowser) for why CEF failed to load.");
		return;
	}

	bIsConnecting = true;
	bShowFallback = true;
	StatusMessage = TEXT("Starting / connecting to local HexNote daemon...");

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	FHexNoteEditorModule::Get().GetDaemonManager().EnsureDaemonRunning(
		[this, AliveGuard](bool bReady, FString Msg)
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return;
			}

			bIsConnecting = false;
			if (!bReady)
			{
				bShowFallback = true;
				StatusMessage = Msg;
				return;
			}

			const FString TargetUrl = FHexNoteEditorModule::Get().GetDaemonManager().BuildEmbeddedBrowserUrl();
			if (TargetUrl.IsEmpty())
			{
				bShowFallback = true;
				StatusMessage = TEXT("HexNote daemon is running, but server.json did not provide a valid port/token.");
				return;
			}

			CurrentLoadedUrl = TargetUrl;
			StatusMessage = TEXT("Loading HexNote UI...");
			if (WebBrowser.IsValid())
			{
				if (WebBridge.IsValid())
				{
					WebBrowser->BindUObject(TEXT("hexnote"), WebBridge.Get(), /*bIsPermanent=*/true);
				}
				WebBrowser->LoadURL(TargetUrl);
			}
		});
}

void SHexNoteBrowserHost::HandleLoadStarted()
{
	if (WebBrowser.IsValid() && WebBridge.IsValid())
	{
		WebBrowser->BindUObject(TEXT("hexnote"), WebBridge.Get(), /*bIsPermanent=*/true);
	}
}

void SHexNoteBrowserHost::HandleLoadCompleted()
{
	if (!CurrentLoadedUrl.IsEmpty() && WebBrowser.IsValid())
	{
		const FString LoadedUrl = WebBrowser->GetUrl();
		if (LoadedUrl.StartsWith(TEXT("http://127.0.0.1"), ESearchCase::IgnoreCase))
		{
			bShowFallback = false;
			bIsConnecting = false;
			StatusMessage = TEXT("Connected");
		}
	}
}

void SHexNoteBrowserHost::HandleLoadError()
{
	bIsConnecting = false;
	bShowFallback = true;
	StatusMessage = TEXT("Failed to load HexNote UI from local daemon. Ensure hexnote.exe is built and click Retry.");
}

bool SHexNoteBrowserHost::HandleBeforePopup(FString Url, FString /*Frame*/)
{
	const FString CleanUrl = Url.TrimStartAndEnd();
	if (CleanUrl.StartsWith(TEXT("http://"), ESearchCase::IgnoreCase)
		|| CleanUrl.StartsWith(TEXT("https://"), ESearchCase::IgnoreCase))
	{
		FPlatformProcess::LaunchURL(*CleanUrl, nullptr, nullptr);
	}
	// Always suppress embedded CEF popup windows
	return true;
}

FReply SHexNoteBrowserHost::HandleRetryClicked()
{
	ConnectAndLoad();
	return FReply::Handled();
}

FReply SHexNoteBrowserHost::HandleOpenSettingsClicked()
{
	if (ISettingsModule* SettingsModule = FModuleManager::GetModulePtr<ISettingsModule>(TEXT("Settings")))
	{
		SettingsModule->ShowViewer(TEXT("Project"), TEXT("Plugins"), TEXT("HexNote"));
	}
	return FReply::Handled();
}

EVisibility SHexNoteBrowserHost::GetFallbackVisibility() const
{
	return bShowFallback ? EVisibility::Visible : EVisibility::Collapsed;
}

EVisibility SHexNoteBrowserHost::GetDropOverlayVisibility() const
{
	return bIsDragOver ? EVisibility::HitTestInvisible : EVisibility::Collapsed;
}

FText SHexNoteBrowserHost::GetStatusBannerText() const
{
	return FText::FromString(StatusMessage);
}

FText SHexNoteBrowserHost::GetHeaderStatusText() const
{
	if (!bShowFallback)
	{
		return NSLOCTEXT("HexNote", "HeaderConnected", "HexNote • Connected (Drag assets or actors here)");
	}
	if (bIsConnecting)
	{
		return NSLOCTEXT("HexNote", "HeaderConnecting", "HexNote • Connecting...");
	}
	return NSLOCTEXT("HexNote", "HeaderOffline", "HexNote • Daemon Offline");
}

bool SHexNoteBrowserHost::IsSupportedDragOp(const FDragDropEvent& DragDropEvent)
{
	if (TSharedPtr<FAssetDragDropOp> AssetOp = DragDropEvent.GetOperationAs<FAssetDragDropOp>())
	{
		return AssetOp->HasAssets() || AssetOp->HasAssetPaths();
	}
	if (TSharedPtr<FActorDragDropOp> ActorOp = DragDropEvent.GetOperationAs<FActorDragDropOp>())
	{
		return ActorOp->Actors.Num() > 0;
	}
	if (TSharedPtr<FCompositeDragDropOp> CompositeOp = DragDropEvent.GetOperationAs<FCompositeDragDropOp>())
	{
		if (TSharedPtr<FActorDragDropOp> SubActorOp = CompositeOp->GetSubOp<FActorDragDropOp>())
		{
			if (SubActorOp->Actors.Num() > 0)
			{
				return true;
			}
		}
		if (TSharedPtr<FAssetDragDropOp> SubAssetOp = CompositeOp->GetSubOp<FAssetDragDropOp>())
		{
			if (SubAssetOp->HasAssets() || SubAssetOp->HasAssetPaths())
			{
				return true;
			}
		}
	}
	return false;
}

FString SHexNoteBrowserHost::SerializeRefsForJavascript(const TArray<FHexNoteDroppedRef>& Refs)
{
	TArray<TSharedPtr<FJsonValue>> Arr;
	Arr.Reserve(Refs.Num());
	for (const FHexNoteDroppedRef& Ref : Refs)
	{
		TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
		Obj->SetStringField(TEXT("label"), Ref.Label);
		Obj->SetStringField(TEXT("uri"), Ref.Uri);
		Obj->SetStringField(TEXT("refType"), Ref.RefType);
		Arr.Add(MakeShared<FJsonValueObject>(Obj));
	}

	FString Json;
	TSharedRef<TJsonWriter<TCHAR, TCondensedJsonPrintPolicy<TCHAR>>> Writer =
		TJsonWriterFactory<TCHAR, TCondensedJsonPrintPolicy<TCHAR>>::Create(&Json);
	FJsonSerializer::Serialize(Arr, Writer);

	// Harden against JS line-separator literals and script-closing sequences
	Json.ReplaceInline(TEXT("\u2028"), TEXT("\\u2028"));
	Json.ReplaceInline(TEXT("\u2029"), TEXT("\\u2029"));
	Json.ReplaceInline(TEXT("</"), TEXT("<\\/"));
	return Json;
}

void SHexNoteBrowserHost::InsertRefs(const TArray<FHexNoteDroppedRef>& Refs)
{
	if (Refs.Num() == 0 || !WebBrowser.IsValid())
	{
		return;
	}

	const FString SafeJson = SerializeRefsForJavascript(Refs);
	const FString Js = FString::Printf(
		TEXT("window.HexUELinks && window.HexUELinks.insertRefs(%s);"),
		*SafeJson);
	WebBrowser->ExecuteJavascript(Js);
}

void SHexNoteBrowserHost::OnDragEnter(const FGeometry& MyGeometry, const FDragDropEvent& DragDropEvent)
{
	if (IsSupportedDragOp(DragDropEvent))
	{
		bIsDragOver = true;
	}
	SCompoundWidget::OnDragEnter(MyGeometry, DragDropEvent);
}

void SHexNoteBrowserHost::OnDragLeave(const FDragDropEvent& DragDropEvent)
{
	bIsDragOver = false;
	SCompoundWidget::OnDragLeave(DragDropEvent);
}

FReply SHexNoteBrowserHost::OnDragOver(const FGeometry& MyGeometry, const FDragDropEvent& DragDropEvent)
{
	if (IsSupportedDragOp(DragDropEvent))
	{
		bIsDragOver = true;
		return FReply::Handled();
	}
	bIsDragOver = false;
	return SCompoundWidget::OnDragOver(MyGeometry, DragDropEvent);
}

FReply SHexNoteBrowserHost::OnDrop(const FGeometry& MyGeometry, const FDragDropEvent& DragDropEvent)
{
	bIsDragOver = false;

	TArray<FHexNoteDroppedRef> DroppedRefs;

	TSharedPtr<FAssetDragDropOp> AssetOp = DragDropEvent.GetOperationAs<FAssetDragDropOp>();
	TSharedPtr<FActorDragDropOp> ActorOp = DragDropEvent.GetOperationAs<FActorDragDropOp>();

	// UE 5.9 Scene Outliner wraps mixed actor+folder drags in FSceneOutlinerDragDropOp (FCompositeDragDropOp)
	if (TSharedPtr<FCompositeDragDropOp> CompositeOp = DragDropEvent.GetOperationAs<FCompositeDragDropOp>())
	{
		if (!ActorOp.IsValid())
		{
			ActorOp = CompositeOp->GetSubOp<FActorDragDropOp>();
		}
		if (!AssetOp.IsValid())
		{
			AssetOp = CompositeOp->GetSubOp<FAssetDragDropOp>();
		}
	}

	if (AssetOp.IsValid())
	{
		if (AssetOp->HasAssets())
		{
			for (const FAssetData& Asset : AssetOp->GetAssets())
			{
				if (!Asset.IsValid())
				{
					continue;
				}
				FHexNoteDroppedRef Ref;
				Ref.Label = Asset.AssetName.ToString();
				Ref.Uri = FHexNoteLinkResolver::BuildAssetUri(Asset.PackageName.ToString());
				Ref.RefType = TEXT("asset");
				DroppedRefs.Add(MoveTemp(Ref));
			}
		}

		if (AssetOp->HasAssetPaths())
		{
			for (const FString& FolderPath : AssetOp->GetAssetPaths())
			{
				if (FolderPath.IsEmpty())
				{
					continue;
				}
				FHexNoteDroppedRef Ref;
				Ref.Label = FPackageName::GetShortName(FolderPath);
				if (Ref.Label.IsEmpty())
				{
					Ref.Label = FolderPath;
				}
				Ref.Uri = FHexNoteLinkResolver::BuildFolderUri(FolderPath);
				Ref.RefType = TEXT("folder");
				DroppedRefs.Add(MoveTemp(Ref));
			}
		}
	}

	if (ActorOp.IsValid())
	{
		for (const TWeakObjectPtr<AActor>& WeakActor : ActorOp->Actors)
		{
			if (const AActor* Actor = WeakActor.Get())
			{
				FHexNoteDroppedRef Ref;
				Ref.Label = Actor->GetActorLabel();
				Ref.Uri = FHexNoteLinkResolver::BuildActorUri(Actor);
				Ref.RefType = TEXT("actor");
				DroppedRefs.Add(MoveTemp(Ref));
			}
		}
	}

	if (DroppedRefs.Num() > 0)
	{
		InsertRefs(DroppedRefs);
		return FReply::Handled();
	}

	return SCompoundWidget::OnDrop(MyGeometry, DragDropEvent);
}
