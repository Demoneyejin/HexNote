// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "Templates/Atomic.h"

struct FAssetData;
struct FToolMenuSection;

/**
 * Registers all UE 5.9 UToolMenus extensions for HexNote:
 *  - Level Editor Toolbar button & Window menu item
 *  - Content Browser Asset & Folder context menus
 *  - Level Viewport / Scene Outliner Actor context menu
 *  - Graph Editor Node context menu (Blueprint, BehaviorTree, Material, StateTree, etc.)
 *  - Level Viewport Camera & Settings menu ("Copy Camera Bookmark to HexNote")
 * Also hooks IAssetRegistry::OnAssetRenamed to detect broken backlinks and offer
 * 1-click rewrite repair via HexNote's /api/ue/rewrite-ref endpoint.
 */
class HEXNOTEEDITOR_API FHexNoteEditorMenus
{
public:
	FHexNoteEditorMenus();
	~FHexNoteEditorMenus();

	void Startup();
	void Shutdown();

private:
	struct FHexNoteMenuTarget
	{
		FString Label;
		FString Uri;
		FString RefType;       // asset | folder | actor | bp-node | camera
		FString BacklinkPath;  // /Game/... path for /api/ue/backlinks?target=
		FString BacklinkGuid;  // optional ActorGuid or NodeGuid for /api/ue/backlinks?guid=
		FString StarterMarkdown;
	};

	void RegisterMenus();
	void PopulateHexNoteSubmenu(FToolMenuSection& Section, const FHexNoteMenuTarget& Target);

	void ExecuteCopyMarkdownLink(const FHexNoteMenuTarget& Target);
	void ExecuteInsertReference(const FHexNoteMenuTarget& Target);
	void ExecuteCreateDocForItem(const FHexNoteMenuTarget& Target);
	void ExecuteOpenLinkedDocs(const FHexNoteMenuTarget& Target);
	void ExecuteCopyCameraBookmark(bool bAlsoInsertIntoHexNote);

	void HandleAssetRenamed(const FAssetData& NewAssetData, const FString& OldObjectPath);

	static void ShowToast(const FString& Message, bool bSuccess = true);

	TSharedPtr<TAtomic<bool>> bIsAlive;
	FDelegateHandle AssetRenamedHandle;
};
