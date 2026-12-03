// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "HexNoteWebBridge.h"
#include "Templates/Atomic.h"
#include "UObject/StrongObjectPtr.h"
#include "Widgets/DeclarativeSyntaxSupport.h"
#include "Widgets/SCompoundWidget.h"

class SWebBrowser;

struct FHexNoteDroppedRef
{
	FString Label;
	FString Uri;
	FString RefType; // asset | folder | actor
};

/**
 * Slate container hosted inside the HexNote Nomad SDockTab.
 * Wraps SWebBrowser, keeps UHexNoteWebBridge GC-safe via TStrongObjectPtr,
 * handles daemon startup/fallback UI, and intercepts native UE Slate drag-and-drop
 * for Content Browser assets/folders (FAssetDragDropOp) and Level Actors (FActorDragDropOp).
 */
class HEXNOTEEDITOR_API SHexNoteBrowserHost : public SCompoundWidget
{
public:
	SLATE_BEGIN_ARGS(SHexNoteBrowserHost) {}
	SLATE_END_ARGS()

	void Construct(const FArguments& InArgs);
	virtual ~SHexNoteBrowserHost() override;

	/** Ensures HexNote daemon is running and loads/reloads the embedded UI URL. */
	void ConnectAndLoad();

	/** Injects one or more UE references directly into the embedded page via window.HexUELinks.insertRefs(...). */
	void InsertRefs(const TArray<FHexNoteDroppedRef>& Refs);

	//~ Begin SWidget Drag-and-Drop Overrides
	virtual void OnDragEnter(const FGeometry& MyGeometry, const FDragDropEvent& DragDropEvent) override;
	virtual void OnDragLeave(const FDragDropEvent& DragDropEvent) override;
	virtual FReply OnDragOver(const FGeometry& MyGeometry, const FDragDropEvent& DragDropEvent) override;
	virtual FReply OnDrop(const FGeometry& MyGeometry, const FDragDropEvent& DragDropEvent) override;
	//~ End SWidget Drag-and-Drop Overrides

private:
	static bool IsSupportedDragOp(const FDragDropEvent& DragDropEvent);
	static FString SerializeRefsForJavascript(const TArray<FHexNoteDroppedRef>& Refs);

	void HandleLoadStarted();
	void HandleLoadCompleted();
	void HandleLoadError();
	bool HandleBeforePopup(FString Url, FString Frame);
	FReply HandleRetryClicked();
	FReply HandleOpenSettingsClicked();

	EVisibility GetFallbackVisibility() const;
	EVisibility GetDropOverlayVisibility() const;
	FText GetStatusBannerText() const;
	FText GetHeaderStatusText() const;

	TSharedPtr<SWebBrowser> WebBrowser;
	TStrongObjectPtr<UHexNoteWebBridge> WebBridge;
	TSharedPtr<TAtomic<bool>> bIsAlive;

	FString CurrentLoadedUrl;
	FString StatusMessage;
	bool bShowFallback = true;
	bool bIsConnecting = true;
	bool bIsDragOver = false;
	/** False when CEF could not be loaded; the panel then explains instead of waiting forever. */
	bool bWebModuleAvailable = true;
};
