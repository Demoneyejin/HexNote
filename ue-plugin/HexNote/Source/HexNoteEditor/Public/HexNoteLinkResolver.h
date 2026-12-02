// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "AssetRegistry/AssetData.h"
#include "WorldPartition/WorldPartitionHandle.h"

class AActor;
class UEdGraph;
class UEdGraphNode;
class UObject;
class UWorld;

struct FHexNoteParsedUri
{
	FString RawUri;
	FString Type; // asset, folder, camera, actor, bp-node, cpp, datatable, tag
	FString Path; // decoded path portion after ue://<type>/
	TMap<FString, FString> QueryParams;

	bool bValid = false;

	FString GetParam(const FString& Key, const FString& DefaultValue = FString()) const
	{
		if (const FString* Found = QueryParams.Find(Key))
		{
			return *Found;
		}
		return DefaultValue;
	}
};

struct FHexNoteNavigateResult
{
	bool bOk = false;
	FString Message;
	FString ResolvedUri;
	FString Error;
};

struct FHexNoteAssetResolution
{
	bool bFound = false;
	bool bWasRedirected = false;
	FAssetData AssetData;
	FString CanonicalPackagePath; // e.g. /Game/Characters/BP_Hero
	FString RedirectUri;          // non-empty if redirected: ue://asset/Game/...
	FString Reason;
};

/**
 * Parses, constructs, resolves, and navigates all canonical ue:// deep links
 * (asset, folder, camera, actor with World Partition / OFPA support, bp-node,
 * cpp with strict path traversal protection, datatable, and tag).
 */
class HEXNOTEEDITOR_API FHexNoteLinkResolver
{
public:
	FHexNoteLinkResolver();
	~FHexNoteLinkResolver();

	/** Parses a ue://<type>/<path>?k=v URI into structured components. */
	static FHexNoteParsedUri ParseUri(const FString& Uri);

	/** Normalizes an asset/package path to /Game/... (strips trailing .ObjectName). */
	static FString NormalizePackagePath(const FString& InPath);

	/** Strips leading '/' for canonical ue://<type>/<PathWithoutLeadingSlash> formatting. */
	static FString StripLeadingSlash(const FString& InPath);

	/** Strict path-traversal guard: validates RelPath stays strictly inside FPaths::ProjectDir(). */
	static bool ResolveSafeProjectFilePath(const FString& RelPath, FString& OutAbsolutePath, FString& OutError);

	/** Resolves an asset path via AssetRegistry + UObjectRedirector chains + FCoreRedirects. */
	static FHexNoteAssetResolution ResolveAssetPath(const FString& RawAssetPath);

	/** Collects all UEdGraphs owned by a Blueprint, Material, BehaviorTree, StateTree, or other UObject asset. */
	static void CollectAssetGraphs(UObject* Asset, TArray<UEdGraph*>& OutGraphs);

	/** Canonical URI builders */
	static FString BuildAssetUri(const FString& PackagePath, const FString& Action = FString());
	static FString BuildFolderUri(const FString& FolderPath);
	static FString BuildCameraUri(const FString& MapPackagePath, const FVector& Location, const FRotator& Rotation);
	static FString BuildActorUri(const FString& MapPackagePath, const FGuid& ActorGuid, const FString& ActorLabel);
	static FString BuildActorUri(const AActor* Actor);
	static FString BuildBpNodeUri(const FString& AssetPackagePath, const FString& GraphName, const FGuid& NodeGuid);
	static FString BuildCppUri(const FString& RelPath, const FString& Symbol = FString(), const FString& UClassName = FString(), int32 Line = 0);
	static FString BuildDataTableUri(const FString& AssetPackagePath, const FString& RowName);
	static FString BuildTagUri(const FString& TagName);
	static FString BuildMarkdownLink(const FString& Label, const FString& Uri);

	/** Executes navigation for any canonical ue:// URI. MUST be called on the GameThread. */
	FHexNoteNavigateResult NavigateUri(const FString& Uri);

	/** Releases any pinned World Partition actor references held to keep navigated actors loaded. */
	void ClearPinnedWorldPartitionRefs();

private:
	FHexNoteNavigateResult NavigateAsset(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateFolder(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateCamera(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateActor(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateBpNode(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateCpp(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateDataTable(const FHexNoteParsedUri& Parsed);
	FHexNoteNavigateResult NavigateTag(const FHexNoteParsedUri& Parsed);

	static UWorld* EnsureMapLoaded(const FString& MapPackagePath, FString& OutError);
	static int32 FindSymbolLineInFile(const FString& AbsolutePath, const FString& Symbol, int32 FallbackLine);
	void HandleWorldCleanup(UWorld* World, bool bSessionEnded, bool bCleanupResources);

	FDelegateHandle WorldCleanupHandle;
	TArray<FWorldPartitionReference> PinnedWorldPartitionRefs;
};
