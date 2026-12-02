// Copyright HexNote. All Rights Reserved.

#include "HexNoteLinkResolver.h"

#include "AssetRegistry/AssetIdentifier.h"
#include "AssetRegistry/AssetRegistryModule.h"
#include "AssetRegistry/IAssetRegistry.h"
#include "ContentBrowserModule.h"
#include "EdGraph/EdGraph.h"
#include "EdGraph/EdGraphNode.h"
#include "Editor.h"
#include "Engine/Blueprint.h"
#include "Engine/DataTable.h"
#include "Engine/World.h"
#include "EngineUtils.h"
#include "FileHelpers.h"
#include "GameplayTagContainer.h"
#include "GameplayTagsManager.h"
#include "GenericPlatform/GenericPlatformHttp.h"
#include "IContentBrowserSingleton.h"
#include "Kismet2/KismetEditorUtilities.h"
#include "Layers/LayersSubsystem.h"
#include "LevelEditorViewport.h"
#include "Misc/FileHelper.h"
#include "Misc/PackageName.h"
#include "Misc/Paths.h"
#include "SourceCodeNavigation.h"
#include "Subsystems/AssetEditorSubsystem.h"
#include "UObject/CoreRedirects.h"
#include "UObject/ObjectRedirector.h"
#include "UObject/UObjectHash.h"
#include "WorldPartition/WorldPartition.h"
#include "WorldPartition/WorldPartitionActorDescInstance.h"
#include "WorldPartition/WorldPartitionHelpers.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteResolver, Log, All);

FHexNoteLinkResolver::FHexNoteLinkResolver()
{
	WorldCleanupHandle = FWorldDelegates::OnWorldCleanup.AddRaw(this, &FHexNoteLinkResolver::HandleWorldCleanup);
}

FHexNoteLinkResolver::~FHexNoteLinkResolver()
{
	if (WorldCleanupHandle.IsValid())
	{
		FWorldDelegates::OnWorldCleanup.Remove(WorldCleanupHandle);
		WorldCleanupHandle.Reset();
	}
	ClearPinnedWorldPartitionRefs();
}

void FHexNoteLinkResolver::HandleWorldCleanup(UWorld* World, bool /*bSessionEnded*/, bool /*bCleanupResources*/)
{
	if (!World || World->WorldType == EWorldType::Editor)
	{
		ClearPinnedWorldPartitionRefs();
	}
}

void FHexNoteLinkResolver::ClearPinnedWorldPartitionRefs()
{
	PinnedWorldPartitionRefs.Empty();
}

FHexNoteParsedUri FHexNoteLinkResolver::ParseUri(const FString& Uri)
{
	FHexNoteParsedUri Result;
	Result.RawUri = Uri.TrimStartAndEnd();

	const FString Prefix = TEXT("ue://");
	if (!Result.RawUri.StartsWith(Prefix, ESearchCase::IgnoreCase))
	{
		return Result;
	}

	FString Remainder = Result.RawUri.Mid(Prefix.Len());

	// Split fragment if any
	FString Fragment;
	int32 HashIdx = INDEX_NONE;
	if (Remainder.FindChar(TEXT('#'), HashIdx))
	{
		Fragment = Remainder.Mid(HashIdx + 1);
		Remainder = Remainder.Left(HashIdx);
	}

	// Split query string
	FString QueryString;
	int32 QueryIdx = INDEX_NONE;
	if (Remainder.FindChar(TEXT('?'), QueryIdx))
	{
		QueryString = Remainder.Mid(QueryIdx + 1);
		Remainder = Remainder.Left(QueryIdx);
	}

	// Split type and path
	int32 SlashIdx = INDEX_NONE;
	if (Remainder.FindChar(TEXT('/'), SlashIdx))
	{
		Result.Type = Remainder.Left(SlashIdx).ToLower();
		Result.Path = FGenericPlatformHttp::UrlDecode(Remainder.Mid(SlashIdx + 1));
	}
	else
	{
		Result.Type = Remainder.ToLower();
		Result.Path = FString();
	}

	// Parse query params
	if (!QueryString.IsEmpty())
	{
		TArray<FString> Pairs;
		QueryString.ParseIntoArray(Pairs, TEXT("&"), true);
		for (const FString& Pair : Pairs)
		{
			FString Key, Val;
			if (Pair.Split(TEXT("="), &Key, &Val))
			{
				Result.QueryParams.Add(
					FGenericPlatformHttp::UrlDecode(Key).ToLower(),
					FGenericPlatformHttp::UrlDecode(Val));
			}
			else if (!Pair.IsEmpty())
			{
				Result.QueryParams.Add(FGenericPlatformHttp::UrlDecode(Pair).ToLower(), TEXT(""));
			}
		}
	}

	Result.bValid = !Result.Type.IsEmpty();
	return Result;
}

FString FHexNoteLinkResolver::NormalizePackagePath(const FString& InPath)
{
	FString Path = InPath.TrimStartAndEnd();
	if (Path.IsEmpty())
	{
		return FString();
	}

	// Handle UE Copy Reference format like: /Script/Engine.Blueprint'/Game/Characters/BP_Hero.BP_Hero'
	int32 QuoteStart = INDEX_NONE;
	int32 QuoteEnd = INDEX_NONE;
	if (Path.FindChar(TEXT('\''), QuoteStart) && Path.FindLastChar(TEXT('\''), QuoteEnd) && QuoteEnd > QuoteStart)
	{
		Path = Path.Mid(QuoteStart + 1, QuoteEnd - QuoteStart - 1);
	}

	Path.ReplaceInline(TEXT("\\"), TEXT("/"));
	while (Path.StartsWith(TEXT("/")))
	{
		Path.RightChopInline(1);
	}
	Path = TEXT("/") + Path;

	// Strip trailing .ObjectName if it's an object path (/Game/Foo/Bar.Bar -> /Game/Foo/Bar)
	int32 DotIdx = INDEX_NONE;
	if (Path.FindLastChar(TEXT('.'), DotIdx))
	{
		int32 LastSlash = INDEX_NONE;
		Path.FindLastChar(TEXT('/'), LastSlash);
		if (DotIdx > LastSlash)
		{
			Path = Path.Left(DotIdx);
		}
	}

	// Remove trailing slash (unless root)
	while (Path.Len() > 1 && Path.EndsWith(TEXT("/")))
	{
		Path.LeftChopInline(1);
	}

	return Path;
}

FString FHexNoteLinkResolver::StripLeadingSlash(const FString& InPath)
{
	FString Out = InPath;
	while (Out.StartsWith(TEXT("/")))
	{
		Out.RightChopInline(1);
	}
	return Out;
}

bool FHexNoteLinkResolver::ResolveSafeProjectFilePath(const FString& RelPath, FString& OutAbsolutePath, FString& OutError)
{
	OutAbsolutePath.Empty();
	OutError.Empty();

	FString CleanRel = RelPath.TrimStartAndEnd();
	if (CleanRel.IsEmpty())
	{
		OutError = TEXT("Empty C++ path.");
		return false;
	}

	// Normalize separators for inspection
	CleanRel.ReplaceInline(TEXT("\\"), TEXT("/"));

	// Reject null bytes, drive letters, UNC paths, leading slashes
	if (CleanRel.Contains(TEXT(":")) || CleanRel.StartsWith(TEXT("/")) || CleanRel.StartsWith(TEXT("~")))
	{
		OutError = TEXT("Path must be project-relative without drive letter or leading slash.");
		return false;
	}

	// Reject any explicit '..' traversal segment
	TArray<FString> Segments;
	CleanRel.ParseIntoArray(Segments, TEXT("/"), false);
	for (const FString& Seg : Segments)
	{
		if (Seg == TEXT(".."))
		{
			OutError = TEXT("Path traversal ('..') is forbidden.");
			return false;
		}
	}

	FString ProjectRoot = FPaths::ConvertRelativePathToFull(FPaths::ProjectDir());
	FPaths::NormalizeDirectoryName(ProjectRoot);
	if (!ProjectRoot.EndsWith(TEXT("/")))
	{
		ProjectRoot += TEXT("/");
	}

	FString Combined = FPaths::ConvertRelativePathToFull(FPaths::Combine(ProjectRoot, CleanRel));
	FPaths::CollapseRelativeDirectories(Combined);
	FPaths::NormalizeFilename(Combined);

	// Final canonical containment check
	if (!Combined.StartsWith(ProjectRoot, ESearchCase::IgnoreCase))
	{
		OutError = TEXT("Resolved path escapes project directory.");
		return false;
	}

	OutAbsolutePath = Combined;
	return true;
}

FHexNoteAssetResolution FHexNoteLinkResolver::ResolveAssetPath(const FString& RawAssetPath)
{
	FHexNoteAssetResolution Res;

	const FString InitialPackagePath = NormalizePackagePath(RawAssetPath);
	if (InitialPackagePath.IsEmpty())
	{
		Res.Reason = TEXT("Empty asset path.");
		return Res;
	}

	IAssetRegistry& AssetRegistry = FModuleManager::LoadModuleChecked<FAssetRegistryModule>(TEXT("AssetRegistry")).Get();

	auto FindPrimaryAssetInPackage = [&AssetRegistry](const FString& PkgPath, FAssetData& OutAsset) -> bool
	{
		TArray<FAssetData> Assets;
		AssetRegistry.GetAssetsByPackageName(FName(*PkgPath), Assets, /*bIncludeOnlyOnDiskAssets=*/false);
		if (Assets.Num() == 0)
		{
			return false;
		}

		// Prefer non-redirector or asset matching package short name
		const FString ShortName = FPackageName::GetShortName(PkgPath);
		for (const FAssetData& Data : Assets)
		{
			if (!Data.IsRedirector() && Data.AssetName.ToString().Equals(ShortName, ESearchCase::IgnoreCase))
			{
				OutAsset = Data;
				return true;
			}
		}
		for (const FAssetData& Data : Assets)
		{
			if (!Data.IsRedirector())
			{
				OutAsset = Data;
				return true;
			}
		}
		OutAsset = Assets[0];
		return true;
	};

	FString CurrentPkgPath = InitialPackagePath;
	FAssetData FoundAsset;

	// Step 1: Direct lookup (plus UObjectRedirector chain following)
	if (FindPrimaryAssetInPackage(CurrentPkgPath, FoundAsset))
	{
		int32 Hops = 0;
		while (FoundAsset.IsRedirector() && Hops < 8)
		{
			++Hops;
			UObject* Loaded = FoundAsset.GetAsset();
			if (UObjectRedirector* Redirector = Cast<UObjectRedirector>(Loaded))
			{
				if (Redirector->DestinationObject)
				{
					CurrentPkgPath = Redirector->DestinationObject->GetOutermost()->GetName();
					Res.bWasRedirected = true;
					if (!FindPrimaryAssetInPackage(CurrentPkgPath, FoundAsset))
					{
						FoundAsset = FAssetData(Redirector->DestinationObject);
						break;
					}
					continue;
				}
			}
			break;
		}

		if (FoundAsset.IsValid() && !FoundAsset.IsRedirector())
		{
			Res.bFound = true;
			Res.AssetData = FoundAsset;
			Res.CanonicalPackagePath = FoundAsset.PackageName.ToString();
			if (Res.bWasRedirected && !Res.CanonicalPackagePath.Equals(InitialPackagePath, ESearchCase::IgnoreCase))
			{
				Res.RedirectUri = BuildAssetUri(Res.CanonicalPackagePath);
				Res.Reason = FString::Printf(TEXT("Asset was redirected to %s"), *Res.CanonicalPackagePath);
			}
			return Res;
		}
	}

	// Step 2: Check FCoreRedirects (package / asset / object redirects)
	{
		const FString ShortName = FPackageName::GetShortName(InitialPackagePath);
		const FString FullObjPath = FString::Printf(TEXT("%s.%s"), *InitialPackagePath, *ShortName);
		const FCoreRedirectObjectName OldObjName(FullObjPath);
		const FCoreRedirectObjectName NewObjName = FCoreRedirects::GetRedirectedName(
			ECoreRedirectFlags::Type_Asset | ECoreRedirectFlags::Type_Package | ECoreRedirectFlags::Type_Object,
			OldObjName,
			ECoreRedirectMatchFlags::AllowPartialMatch);

		if (NewObjName.IsValid() && NewObjName != OldObjName)
		{
			const FString RedirectedPkg = !NewObjName.PackageName.IsNone()
				? NormalizePackagePath(NewObjName.PackageName.ToString())
				: NormalizePackagePath(NewObjName.ToString());

			if (!RedirectedPkg.IsEmpty() && FindPrimaryAssetInPackage(RedirectedPkg, FoundAsset) && !FoundAsset.IsRedirector())
			{
				Res.bFound = true;
				Res.bWasRedirected = true;
				Res.AssetData = FoundAsset;
				Res.CanonicalPackagePath = FoundAsset.PackageName.ToString();
				Res.RedirectUri = BuildAssetUri(Res.CanonicalPackagePath);
				Res.Reason = FString::Printf(TEXT("Redirected via CoreRedirects to %s"), *Res.CanonicalPackagePath);
				return Res;
			}
		}
	}

	// Step 3: Check direct FSoftObjectPath (handles assets not yet matching package-name heuristic)
	{
		const FString ShortName = FPackageName::GetShortName(InitialPackagePath);
		const FSoftObjectPath SoftPath(FString::Printf(TEXT("%s.%s"), *InitialPackagePath, *ShortName));
		FAssetData ByPath = AssetRegistry.GetAssetByObjectPath(SoftPath, /*bIncludeOnlyOnDiskAssets=*/false);
		if (ByPath.IsValid() && !ByPath.IsRedirector())
		{
			Res.bFound = true;
			Res.AssetData = ByPath;
			Res.CanonicalPackagePath = ByPath.PackageName.ToString();
			return Res;
		}
	}

	Res.bFound = false;
	Res.Reason = FString::Printf(TEXT("Asset not found: %s"), *InitialPackagePath);
	return Res;
}

void FHexNoteLinkResolver::CollectAssetGraphs(UObject* Asset, TArray<UEdGraph*>& OutGraphs)
{
	OutGraphs.Reset();
	if (!Asset)
	{
		return;
	}

	if (UBlueprint* Blueprint = Cast<UBlueprint>(Asset))
	{
		Blueprint->GetAllGraphs(OutGraphs);
	}

	// Also collect any UEdGraph subobjects (Materials, BehaviorTrees, StateTrees, ControlRig, AnimGraphs, etc.)
	ForEachObjectWithOuter(Asset, [&OutGraphs](UObject* SubObj)
	{
		if (UEdGraph* Graph = Cast<UEdGraph>(SubObj))
		{
			OutGraphs.AddUnique(Graph);
		}
	}, EGetObjectsFlags::IncludeNestedObjects);
}

FString FHexNoteLinkResolver::BuildAssetUri(const FString& PackagePath, const FString& Action)
{
	const FString Norm = StripLeadingSlash(NormalizePackagePath(PackagePath));
	if (Action.IsEmpty() || Action.Equals(TEXT("open"), ESearchCase::IgnoreCase))
	{
		return FString::Printf(TEXT("ue://asset/%s"), *Norm);
	}
	return FString::Printf(TEXT("ue://asset/%s?action=%s"), *Norm, *FGenericPlatformHttp::UrlEncode(Action));
}

FString FHexNoteLinkResolver::BuildFolderUri(const FString& FolderPath)
{
	FString Clean = FolderPath.TrimStartAndEnd();
	Clean.ReplaceInline(TEXT("\\"), TEXT("/"));
	while (Clean.StartsWith(TEXT("/")))
	{
		Clean.RightChopInline(1);
	}
	while (Clean.EndsWith(TEXT("/")))
	{
		Clean.LeftChopInline(1);
	}
	return FString::Printf(TEXT("ue://folder/%s"), *Clean);
}

FString FHexNoteLinkResolver::BuildCameraUri(const FString& MapPackagePath, const FVector& Location, const FRotator& Rotation)
{
	const FString NormMap = StripLeadingSlash(NormalizePackagePath(MapPackagePath));
	return FString::Printf(
		TEXT("ue://camera/%s?loc=%.1f,%.1f,%.1f&rot=%.1f,%.1f,%.1f"),
		*NormMap,
		Location.X, Location.Y, Location.Z,
		Rotation.Pitch, Rotation.Yaw, Rotation.Roll);
}

FString FHexNoteLinkResolver::BuildActorUri(const FString& MapPackagePath, const FGuid& ActorGuid, const FString& ActorLabel)
{
	const FString NormMap = StripLeadingSlash(NormalizePackagePath(MapPackagePath));
	const FString GuidStr = ActorGuid.ToString(EGuidFormats::Digits);
	if (ActorLabel.IsEmpty())
	{
		return FString::Printf(TEXT("ue://actor/%s?guid=%s"), *NormMap, *GuidStr);
	}
	return FString::Printf(
		TEXT("ue://actor/%s?guid=%s&label=%s"),
		*NormMap,
		*GuidStr,
		*FGenericPlatformHttp::UrlEncode(ActorLabel));
}

FString FHexNoteLinkResolver::BuildActorUri(const AActor* Actor)
{
	if (!Actor)
	{
		return FString();
	}
	const UWorld* World = Actor->GetWorld();
	const FString MapPkg = World ? World->GetOutermost()->GetName() : TEXT("/Game/Untitled");
	return BuildActorUri(MapPkg, Actor->GetActorGuid(), Actor->GetActorLabel());
}

FString FHexNoteLinkResolver::BuildBpNodeUri(const FString& AssetPackagePath, const FString& GraphName, const FGuid& NodeGuid)
{
	const FString NormAsset = StripLeadingSlash(NormalizePackagePath(AssetPackagePath));
	return FString::Printf(
		TEXT("ue://bp-node/%s?graph=%s&node=%s"),
		*NormAsset,
		*FGenericPlatformHttp::UrlEncode(GraphName),
		*NodeGuid.ToString(EGuidFormats::Digits));
}

FString FHexNoteLinkResolver::BuildCppUri(const FString& RelPath, const FString& Symbol, const FString& UClassName, int32 Line)
{
	FString CleanRel = RelPath;
	CleanRel.ReplaceInline(TEXT("\\"), TEXT("/"));
	while (CleanRel.StartsWith(TEXT("/")))
	{
		CleanRel.RightChopInline(1);
	}

	FString Uri = FString::Printf(TEXT("ue://cpp/%s"), *CleanRel);
	TArray<FString> Params;
	if (!Symbol.IsEmpty())
	{
		Params.Add(FString::Printf(TEXT("symbol=%s"), *FGenericPlatformHttp::UrlEncode(Symbol)));
	}
	if (!UClassName.IsEmpty())
	{
		Params.Add(FString::Printf(TEXT("uclass=%s"), *FGenericPlatformHttp::UrlEncode(UClassName)));
	}
	if (Line > 0)
	{
		Params.Add(FString::Printf(TEXT("line=%d"), Line));
	}
	if (Params.Num() > 0)
	{
		Uri += TEXT("?") + FString::Join(Params, TEXT("&"));
	}
	return Uri;
}

FString FHexNoteLinkResolver::BuildDataTableUri(const FString& AssetPackagePath, const FString& RowName)
{
	const FString NormAsset = StripLeadingSlash(NormalizePackagePath(AssetPackagePath));
	if (RowName.IsEmpty())
	{
		return FString::Printf(TEXT("ue://datatable/%s"), *NormAsset);
	}
	return FString::Printf(TEXT("ue://datatable/%s?row=%s"), *NormAsset, *FGenericPlatformHttp::UrlEncode(RowName));
}

FString FHexNoteLinkResolver::BuildTagUri(const FString& TagName)
{
	return FString::Printf(TEXT("ue://tag/%s"), *TagName.TrimStartAndEnd());
}

FString FHexNoteLinkResolver::BuildMarkdownLink(const FString& Label, const FString& Uri)
{
	FString SafeLabel = Label;
	SafeLabel.ReplaceInline(TEXT("["), TEXT("\\["));
	SafeLabel.ReplaceInline(TEXT("]"), TEXT("\\]"));
	return FString::Printf(TEXT("[%s](%s)"), *SafeLabel, *Uri);
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateUri(const FString& Uri)
{
	check(IsInGameThread());

	FHexNoteNavigateResult Res;
	const FHexNoteParsedUri Parsed = ParseUri(Uri);
	if (!Parsed.bValid)
	{
		Res.Error = FString::Printf(TEXT("Invalid ue:// URI: %s"), *Uri);
		return Res;
	}

	if (Parsed.Type == TEXT("asset"))
	{
		return NavigateAsset(Parsed);
	}
	if (Parsed.Type == TEXT("folder"))
	{
		return NavigateFolder(Parsed);
	}
	if (Parsed.Type == TEXT("camera"))
	{
		return NavigateCamera(Parsed);
	}
	if (Parsed.Type == TEXT("actor"))
	{
		return NavigateActor(Parsed);
	}
	if (Parsed.Type == TEXT("bp-node"))
	{
		return NavigateBpNode(Parsed);
	}
	if (Parsed.Type == TEXT("cpp"))
	{
		return NavigateCpp(Parsed);
	}
	if (Parsed.Type == TEXT("datatable"))
	{
		return NavigateDataTable(Parsed);
	}
	if (Parsed.Type == TEXT("tag"))
	{
		return NavigateTag(Parsed);
	}

	Res.Error = FString::Printf(TEXT("Unsupported ue:// link type: %s"), *Parsed.Type);
	return Res;
}

UWorld* FHexNoteLinkResolver::EnsureMapLoaded(const FString& MapPackagePath, FString& OutError)
{
	if (!GEditor)
	{
		OutError = TEXT("Unreal Editor is not initialized.");
		return nullptr;
	}

	UWorld* CurrentWorld = GEditor->GetEditorWorldContext().World();
	const FString NormMap = NormalizePackagePath(MapPackagePath);

	if (NormMap.IsEmpty())
	{
		if (CurrentWorld)
		{
			return CurrentWorld;
		}
		OutError = TEXT("No map path specified and no editor world is currently loaded.");
		return nullptr;
	}

	if (CurrentWorld && CurrentWorld->GetOutermost()->GetName().Equals(NormMap, ESearchCase::IgnoreCase))
	{
		return CurrentWorld;
	}

	// Verify map file exists before attempting load
	FString MapFilename;
	if (!FPackageName::TryConvertLongPackageNameToFilename(NormMap, MapFilename, FPackageName::GetMapPackageExtension())
		|| !FPaths::FileExists(MapFilename))
	{
		// Try resolving redirector for renamed map
		const FHexNoteAssetResolution Resolved = ResolveAssetPath(NormMap);
		if (!Resolved.bFound
			|| !FPackageName::TryConvertLongPackageNameToFilename(Resolved.CanonicalPackagePath, MapFilename, FPackageName::GetMapPackageExtension())
			|| !FPaths::FileExists(MapFilename))
		{
			OutError = FString::Printf(TEXT("Map package not found on disk: %s"), *NormMap);
			return nullptr;
		}
	}

	UWorld* LoadedWorld = UEditorLoadingAndSavingUtils::LoadMap(MapFilename);
	if (!LoadedWorld)
	{
		OutError = FString::Printf(TEXT("Failed to load map: %s"), *NormMap);
		return nullptr;
	}
	return LoadedWorld;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateAsset(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;
	if (!GEditor)
	{
		Res.Error = TEXT("GEditor is unavailable.");
		return Res;
	}

	const FHexNoteAssetResolution AssetRes = ResolveAssetPath(Parsed.Path);
	if (!AssetRes.bFound)
	{
		Res.Error = AssetRes.Reason;
		return Res;
	}

	const FString Action = Parsed.GetParam(TEXT("action"), TEXT("open")).ToLower();
	Res.ResolvedUri = BuildAssetUri(AssetRes.CanonicalPackagePath, Action);

	if (Action == TEXT("reveal"))
	{
		TArray<FAssetData> AssetsToSync;
		AssetsToSync.Add(AssetRes.AssetData);
		FContentBrowserModule& CBModule = FModuleManager::LoadModuleChecked<FContentBrowserModule>(TEXT("ContentBrowser"));
		CBModule.Get().SyncBrowserToAssets(AssetsToSync, /*bAllowLockedBrowsers=*/true, /*bFocusContentBrowser=*/true);

		Res.bOk = true;
		Res.Message = FString::Printf(TEXT("Revealed %s in Content Browser"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	UObject* LoadedAsset = AssetRes.AssetData.GetAsset();
	if (!LoadedAsset)
	{
		Res.Error = FString::Printf(TEXT("Failed to load asset: %s"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	// If it's a UWorld / Map asset, open it as a map cleanly via LoadMap
	if (LoadedAsset->IsA<UWorld>())
	{
		FString MapErr;
		if (!EnsureMapLoaded(AssetRes.CanonicalPackagePath, MapErr))
		{
			Res.Error = MapErr;
			return Res;
		}
		Res.bOk = true;
		Res.Message = FString::Printf(TEXT("Loaded map %s"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	UAssetEditorSubsystem* AssetEditorSubsystem = GEditor->GetEditorSubsystem<UAssetEditorSubsystem>();
	if (!AssetEditorSubsystem || !AssetEditorSubsystem->OpenEditorForAsset(LoadedAsset))
	{
		Res.Error = FString::Printf(TEXT("Failed to open asset editor for %s"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	Res.bOk = true;
	Res.Message = FString::Printf(TEXT("Opened %s"), *AssetRes.CanonicalPackagePath);
	return Res;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateFolder(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;
	FString FolderPath = NormalizePackagePath(Parsed.Path);
	if (FolderPath.IsEmpty())
	{
		Res.Error = TEXT("Empty folder path.");
		return Res;
	}

	FContentBrowserModule& CBModule = FModuleManager::LoadModuleChecked<FContentBrowserModule>(TEXT("ContentBrowser"));
	CBModule.Get().SyncBrowserToFolders({ FolderPath }, /*bAllowLockedBrowsers=*/true, /*bFocusContentBrowser=*/true);

	Res.bOk = true;
	Res.ResolvedUri = BuildFolderUri(FolderPath);
	Res.Message = FString::Printf(TEXT("Synced Content Browser to folder %s"), *FolderPath);
	return Res;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateCamera(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;

	const FString NormMap = NormalizePackagePath(Parsed.Path);
	FString MapErr;
	UWorld* CurrentWorld = GEditor ? GEditor->GetEditorWorldContext().World() : nullptr;
	if (!CurrentWorld || (!NormMap.IsEmpty() && !CurrentWorld->GetOutermost()->GetName().Equals(NormMap, ESearchCase::IgnoreCase)))
	{
		ClearPinnedWorldPartitionRefs();
	}

	UWorld* World = EnsureMapLoaded(NormMap, MapErr);
	if (!World)
	{
		Res.Error = MapErr;
		return Res;
	}

	FVector Loc = FVector::ZeroVector;
	FRotator Rot = FRotator::ZeroRotator;
	bool bHasLoc = false;
	bool bHasRot = false;

	const FString LocStr = Parsed.GetParam(TEXT("loc"));
	if (!LocStr.IsEmpty())
	{
		TArray<FString> Parts;
		LocStr.ParseIntoArray(Parts, TEXT(","), true);
		if (Parts.Num() == 3)
		{
			Loc.X = FCString::Atod(*Parts[0]);
			Loc.Y = FCString::Atod(*Parts[1]);
			Loc.Z = FCString::Atod(*Parts[2]);
			bHasLoc = true;
		}
	}

	const FString RotStr = Parsed.GetParam(TEXT("rot"));
	if (!RotStr.IsEmpty())
	{
		TArray<FString> Parts;
		RotStr.ParseIntoArray(Parts, TEXT(","), true);
		if (Parts.Num() == 3)
		{
			Rot.Pitch = FCString::Atod(*Parts[0]);
			Rot.Yaw = FCString::Atod(*Parts[1]);
			Rot.Roll = FCString::Atod(*Parts[2]);
			bHasRot = true;
		}
	}

	// Optional visibility for comma-separated Editor Layers
	const FString LayersStr = Parsed.GetParam(TEXT("layers"));
	if (!LayersStr.IsEmpty())
	{
		if (ULayersSubsystem* LayersSubsystem = GEditor->GetEditorSubsystem<ULayersSubsystem>())
		{
			TArray<FString> LayerNames;
			LayersStr.ParseIntoArray(LayerNames, TEXT(","), true);
			TArray<FName> LayerFNames;
			for (const FString& LName : LayerNames)
			{
				const FString Trimmed = LName.TrimStartAndEnd();
				if (!Trimmed.IsEmpty())
				{
					LayerFNames.Add(FName(*Trimmed));
				}
			}
			if (LayerFNames.Num() > 0)
			{
				LayersSubsystem->SetLayersVisibility(LayerFNames, /*bIsVisible=*/true);
			}
		}
	}

	FLevelEditorViewportClient* TargetViewport = nullptr;
	if (GCurrentLevelEditingViewportClient && GCurrentLevelEditingViewportClient->IsPerspective())
	{
		TargetViewport = GCurrentLevelEditingViewportClient;
	}
	if (!TargetViewport)
	{
		for (FLevelEditorViewportClient* Client : GEditor->GetLevelViewportClients())
		{
			if (Client && Client->IsPerspective())
			{
				TargetViewport = Client;
				break;
			}
		}
	}

	if (!TargetViewport)
	{
		Res.Error = TEXT("No perspective Level Editor viewport is open.");
		return Res;
	}

	if (bHasLoc)
	{
		TargetViewport->SetViewLocation(Loc);
	}
	if (bHasRot)
	{
		TargetViewport->SetViewRotation(Rot);
	}
	TargetViewport->Invalidate();

	Res.bOk = true;
	Res.ResolvedUri = BuildCameraUri(
		World->GetOutermost()->GetName(),
		bHasLoc ? Loc : TargetViewport->GetViewLocation(),
		bHasRot ? Rot : TargetViewport->GetViewRotation());
	Res.Message = FString::Printf(TEXT("Moved viewport camera in %s"), *World->GetOutermost()->GetName());
	return Res;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateActor(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;

	const FString NormMap = NormalizePackagePath(Parsed.Path);
	UWorld* CurrentWorld = GEditor ? GEditor->GetEditorWorldContext().World() : nullptr;
	if (!CurrentWorld || (!NormMap.IsEmpty() && !CurrentWorld->GetOutermost()->GetName().Equals(NormMap, ESearchCase::IgnoreCase)))
	{
		ClearPinnedWorldPartitionRefs();
	}

	FString MapErr;
	UWorld* World = EnsureMapLoaded(NormMap, MapErr);
	if (!World)
	{
		Res.Error = MapErr;
		return Res;
	}

	const FString GuidStr = Parsed.GetParam(TEXT("guid"));
	const FString LabelStr = Parsed.GetParam(TEXT("label"));

	FGuid TargetGuid;
	const bool bHasValidGuid = !GuidStr.IsEmpty() && FGuid::Parse(GuidStr, TargetGuid);

	AActor* FoundActor = nullptr;

	// 1. Search currently loaded actors by GUID first
	if (bHasValidGuid)
	{
		for (TActorIterator<AActor> It(World); It; ++It)
		{
			AActor* Candidate = *It;
			if (IsValid(Candidate) && Candidate->GetActorGuid() == TargetGuid)
			{
				FoundActor = Candidate;
				break;
			}
		}
	}

	// 2. If not loaded yet, check World Partition / OFPA actor descriptors (safe null check!)
	if (!FoundActor)
	{
		if (UWorldPartition* WorldPartition = World->GetWorldPartition())
		{
			FWorldPartitionActorDescInstance* TargetDesc = nullptr;
			if (bHasValidGuid)
			{
				TargetDesc = WorldPartition->GetActorDescInstance(TargetGuid);
			}

			if (!TargetDesc && !LabelStr.IsEmpty())
			{
				FGuid MatchedGuid;
				FWorldPartitionHelpers::ForEachActorDescInstance(WorldPartition, [&LabelStr, &MatchedGuid](const FWorldPartitionActorDescInstance* Desc) -> bool
				{
					if (Desc && (Desc->GetActorLabelString().Equals(LabelStr, ESearchCase::IgnoreCase)
						|| Desc->GetActorNameString().Equals(LabelStr, ESearchCase::IgnoreCase)))
					{
						MatchedGuid = Desc->GetGuid();
						return false; // stop iteration
					}
					return true;
				});

				if (MatchedGuid.IsValid())
				{
					TargetDesc = WorldPartition->GetActorDescInstance(MatchedGuid);
				}
			}

			if (TargetDesc)
			{
				if (!TargetDesc->IsLoaded())
				{
					const FBox Bounds = TargetDesc->GetEditorBounds();
					if (Bounds.IsValid)
					{
						WorldPartition->CreateLoadedEditorRegion(
							Bounds.ExpandBy(200.0),
							/*bInUserCreated=*/true,
							FText::FromString(TEXT("HexNote Actor")));
					}

					// Also pin via FWorldPartitionReference so the actor is loaded immediately
					if (!TargetDesc->IsLoaded())
					{
						if (PinnedWorldPartitionRefs.Num() >= 16)
						{
							PinnedWorldPartitionRefs.RemoveAt(0);
						}
						PinnedWorldPartitionRefs.Emplace(TargetDesc);
					}
				}

				FoundActor = TargetDesc->GetActor();
			}
		}
	}

	// 3. Fallback search among loaded actors by label/name if GUID didn't match
	if (!FoundActor && !LabelStr.IsEmpty())
	{
		for (TActorIterator<AActor> It(World); It; ++It)
		{
			AActor* Candidate = *It;
			if (IsValid(Candidate)
				&& (Candidate->GetActorLabel().Equals(LabelStr, ESearchCase::IgnoreCase)
					|| Candidate->GetName().Equals(LabelStr, ESearchCase::IgnoreCase)))
			{
				FoundActor = Candidate;
				break;
			}
		}
	}

	if (!FoundActor)
	{
		Res.Error = FString::Printf(TEXT("Actor not found in %s (guid=%s, label=%s)"), *World->GetOutermost()->GetName(), *GuidStr, *LabelStr);
		return Res;
	}

	GEditor->SelectNone(/*bNoteSelectionChange=*/false, /*bDeselectBSPSurfs=*/true);
	GEditor->SelectActor(FoundActor, /*bInSelected=*/true, /*bNotify=*/true, /*bSelectEvenIfHidden=*/true);
	GEditor->MoveViewportCamerasToActor(*FoundActor, /*bActiveViewportOnly=*/false);

	Res.bOk = true;
	Res.ResolvedUri = BuildActorUri(FoundActor);
	Res.Message = FString::Printf(TEXT("Selected and focused actor '%s'"), *FoundActor->GetActorLabel());
	return Res;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateBpNode(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;
	if (!GEditor)
	{
		Res.Error = TEXT("GEditor is unavailable.");
		return Res;
	}

	const FHexNoteAssetResolution AssetRes = ResolveAssetPath(Parsed.Path);
	if (!AssetRes.bFound)
	{
		Res.Error = AssetRes.Reason;
		return Res;
	}

	UObject* Asset = AssetRes.AssetData.GetAsset();
	if (!Asset)
	{
		Res.Error = FString::Printf(TEXT("Failed to load graph asset: %s"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	UAssetEditorSubsystem* AssetEditorSubsystem = GEditor->GetEditorSubsystem<UAssetEditorSubsystem>();
	if (AssetEditorSubsystem)
	{
		AssetEditorSubsystem->OpenEditorForAsset(Asset);
	}

	const FString GraphName = Parsed.GetParam(TEXT("graph"));
	const FString NodeGuidStr = Parsed.GetParam(TEXT("node"));
	FGuid TargetNodeGuid;
	const bool bHasNodeGuid = !NodeGuidStr.IsEmpty() && FGuid::Parse(NodeGuidStr, TargetNodeGuid);

	TArray<UEdGraph*> Graphs;
	CollectAssetGraphs(Asset, Graphs);

	UEdGraph* MatchedGraph = nullptr;
	UEdGraphNode* MatchedNode = nullptr;

	for (UEdGraph* Graph : Graphs)
	{
		if (!Graph)
		{
			continue;
		}
		const bool bGraphMatches = !GraphName.IsEmpty() && Graph->GetName().Equals(GraphName, ESearchCase::IgnoreCase);
		if (bGraphMatches && !MatchedGraph)
		{
			MatchedGraph = Graph;
		}

		if (bHasNodeGuid)
		{
			for (UEdGraphNode* Node : Graph->Nodes)
			{
				if (Node && Node->NodeGuid == TargetNodeGuid)
				{
					MatchedNode = Node;
					MatchedGraph = Graph;
					break;
				}
			}
			if (MatchedNode)
			{
				break;
			}
		}
	}

	if (bHasNodeGuid && !MatchedNode)
	{
		Res.Error = FString::Printf(TEXT("Graph node GUID %s not found in %s"), *NodeGuidStr, *AssetRes.CanonicalPackagePath);
		return Res;
	}

	UObject* FocusTarget = MatchedNode ? static_cast<UObject*>(MatchedNode) : static_cast<UObject*>(MatchedGraph);
	if (FocusTarget)
	{
		FKismetEditorUtilities::BringKismetToFocusAttentionOnObject(FocusTarget, /*bRequestRename=*/false);
		if (AssetEditorSubsystem)
		{
			if (IAssetEditorInstance* EditorInst = AssetEditorSubsystem->FindEditorForAsset(Asset, true))
			{
				EditorInst->FocusWindow(FocusTarget);
			}
		}
	}

	Res.bOk = true;
	if (MatchedNode && MatchedGraph)
	{
		Res.ResolvedUri = BuildBpNodeUri(AssetRes.CanonicalPackagePath, MatchedGraph->GetName(), MatchedNode->NodeGuid);
		Res.Message = FString::Printf(TEXT("Focused node '%s' in %s (%s)"),
			*MatchedNode->GetNodeTitle(ENodeTitleType::ListView).ToString(),
			*AssetRes.CanonicalPackagePath,
			*MatchedGraph->GetName());
	}
	else if (MatchedGraph)
	{
		Res.ResolvedUri = BuildAssetUri(AssetRes.CanonicalPackagePath);
		Res.Message = FString::Printf(TEXT("Focused graph '%s' in %s"), *MatchedGraph->GetName(), *AssetRes.CanonicalPackagePath);
	}
	else
	{
		Res.ResolvedUri = BuildAssetUri(AssetRes.CanonicalPackagePath);
		Res.Message = FString::Printf(TEXT("Opened %s"), *AssetRes.CanonicalPackagePath);
	}
	return Res;
}

int32 FHexNoteLinkResolver::FindSymbolLineInFile(const FString& AbsolutePath, const FString& Symbol, int32 FallbackLine)
{
	const int32 SafeFallback = FMath::Max(1, FallbackLine);
	if (Symbol.IsEmpty())
	{
		return SafeFallback;
	}

	TArray<FString> Lines;
	if (!FFileHelper::LoadFileToStringArray(Lines, *AbsolutePath))
	{
		return SafeFallback;
	}

	// Pass 1: Look for strong declaration/definition patterns (Class::Symbol, class Symbol, struct Symbol, Symbol()
	const FString QualifiedPattern = TEXT("::") + Symbol;
	const FString ClassPattern = TEXT("class ") + Symbol;
	const FString StructPattern = TEXT("struct ") + Symbol;
	const FString EnumPattern = TEXT("enum ") + Symbol;
	int32 WeakMatchLine = 0;

	for (int32 i = 0; i < Lines.Num(); ++i)
	{
		const FString& Line = Lines[i];
		const int32 LineNum = i + 1;
		const FString Trimmed = Line.TrimStart();
		if (Trimmed.StartsWith(TEXT("//")) || Trimmed.StartsWith(TEXT("*")))
		{
			continue;
		}

		if (Line.Contains(QualifiedPattern) || Line.Contains(ClassPattern) || Line.Contains(StructPattern) || Line.Contains(EnumPattern))
		{
			return LineNum;
		}

		if (WeakMatchLine == 0)
		{
			int32 Idx = Line.Find(Symbol, ESearchCase::CaseSensitive);
			while (Idx != INDEX_NONE)
			{
				const bool bLeftBoundary = (Idx == 0) || !(FChar::IsAlnum(Line[Idx - 1]) || Line[Idx - 1] == TEXT('_'));
				const int32 EndIdx = Idx + Symbol.Len();
				const bool bRightBoundary = (EndIdx >= Line.Len()) || !(FChar::IsAlnum(Line[EndIdx]) || Line[EndIdx] == TEXT('_'));
				if (bLeftBoundary && bRightBoundary)
				{
					WeakMatchLine = LineNum;
					break;
				}
				Idx = Line.Find(Symbol, ESearchCase::CaseSensitive, ESearchDir::FromStart, Idx + 1);
			}
		}
	}

	return WeakMatchLine > 0 ? WeakMatchLine : SafeFallback;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateCpp(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;

	const FString Symbol = Parsed.GetParam(TEXT("symbol"));
	const FString UClassParam = Parsed.GetParam(TEXT("uclass"));
	const FString LineParam = Parsed.GetParam(TEXT("line"));
	const int32 RequestedLine = LineParam.IsEmpty() ? 1 : FMath::Max(1, FCString::Atoi(*LineParam));

	// Always validate RelPath against path traversal if supplied!
	FString FullPath;
	if (!Parsed.Path.IsEmpty())
	{
		FString PathErr;
		if (!ResolveSafeProjectFilePath(Parsed.Path, FullPath, PathErr))
		{
			Res.Error = PathErr;
			return Res;
		}
	}

	// 1. Try UE UHT reflection navigation when uclass is provided
	if (!UClassParam.IsEmpty())
	{
		auto FindReflectionClass = [](const FString& Name) -> UClass*
		{
			if (UClass* Direct = FindFirstObject<UClass>(*Name, EFindFirstObjectOptions::ExactClass))
			{
				return Direct;
			}
			// UE strips A/U prefixes for UClass names
			if (Name.Len() > 1 && (Name[0] == TEXT('A') || Name[0] == TEXT('U')))
			{
				return FindFirstObject<UClass>(*Name.Mid(1), EFindFirstObjectOptions::ExactClass);
			}
			return nullptr;
		};

		if (UClass* FoundClass = FindReflectionClass(UClassParam))
		{
			if (!Symbol.IsEmpty())
			{
				// Strip Class:: prefix if present
				FString MemberName = Symbol;
				FString LeftPart, RightPart;
				if (Symbol.Split(TEXT("::"), &LeftPart, &RightPart))
				{
					MemberName = RightPart;
				}

				if (UFunction* Func = FoundClass->FindFunctionByName(FName(*MemberName)))
				{
					if (FSourceCodeNavigation::CanNavigateToFunction(Func) && FSourceCodeNavigation::NavigateToFunction(Func))
					{
						Res.bOk = true;
						Res.ResolvedUri = Parsed.RawUri;
						Res.Message = FString::Printf(TEXT("Navigated to UFunction %s::%s"), *FoundClass->GetName(), *MemberName);
						return Res;
					}
				}
				if (FProperty* Prop = FoundClass->FindPropertyByName(FName(*MemberName)))
				{
					if (FSourceCodeNavigation::CanNavigateToProperty(Prop) && FSourceCodeNavigation::NavigateToProperty(Prop))
					{
						Res.bOk = true;
						Res.ResolvedUri = Parsed.RawUri;
						Res.Message = FString::Printf(TEXT("Navigated to FProperty %s::%s"), *FoundClass->GetName(), *MemberName);
						return Res;
					}
				}
			}
			else if (FSourceCodeNavigation::CanNavigateToClass(FoundClass) && FSourceCodeNavigation::NavigateToClass(FoundClass))
			{
				Res.bOk = true;
				Res.ResolvedUri = Parsed.RawUri;
				Res.Message = FString::Printf(TEXT("Navigated to UClass %s"), *FoundClass->GetName());
				return Res;
			}
		}
	}

	// 2. Direct project-relative source file navigation with live symbol scan + line fallback
	if (FullPath.IsEmpty())
	{
		Res.Error = TEXT("No source file path provided and UHT symbol did not resolve.");
		return Res;
	}

	if (!FPaths::FileExists(FullPath))
	{
		Res.Error = FString::Printf(TEXT("Source file not found: %s"), *Parsed.Path);
		return Res;
	}

	const int32 TargetLine = FindSymbolLineInFile(FullPath, Symbol, RequestedLine);
	if (!FSourceCodeNavigation::OpenSourceFile(FullPath, TargetLine, 0))
	{
		Res.Error = FString::Printf(TEXT("Failed to open source file in IDE: %s:%d"), *Parsed.Path, TargetLine);
		return Res;
	}

	Res.bOk = true;
	Res.ResolvedUri = BuildCppUri(Parsed.Path, Symbol, UClassParam, TargetLine);
	Res.Message = FString::Printf(TEXT("Opened %s at line %d"), *Parsed.Path, TargetLine);
	return Res;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateDataTable(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;
	if (!GEditor)
	{
		Res.Error = TEXT("GEditor is unavailable.");
		return Res;
	}

	const FHexNoteAssetResolution AssetRes = ResolveAssetPath(Parsed.Path);
	if (!AssetRes.bFound)
	{
		Res.Error = AssetRes.Reason;
		return Res;
	}

	UDataTable* DataTable = Cast<UDataTable>(AssetRes.AssetData.GetAsset());
	if (!DataTable)
	{
		Res.Error = FString::Printf(TEXT("Asset is not a UDataTable: %s"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	const FString RowName = Parsed.GetParam(TEXT("row"));
	bool bRowExists = true;
	if (!RowName.IsEmpty())
	{
		bRowExists = DataTable->GetRowNames().Contains(FName(*RowName));
	}

	UAssetEditorSubsystem* AssetEditorSubsystem = GEditor->GetEditorSubsystem<UAssetEditorSubsystem>();
	if (!AssetEditorSubsystem || !AssetEditorSubsystem->OpenEditorForAsset(DataTable))
	{
		Res.Error = FString::Printf(TEXT("Failed to open DataTable editor for %s"), *AssetRes.CanonicalPackagePath);
		return Res;
	}

	Res.bOk = true;
	Res.ResolvedUri = BuildDataTableUri(AssetRes.CanonicalPackagePath, RowName);
	if (!RowName.IsEmpty())
	{
		Res.Message = bRowExists
			? FString::Printf(TEXT("Opened DataTable %s (Row: %s)"), *AssetRes.CanonicalPackagePath, *RowName)
			: FString::Printf(TEXT("Opened DataTable %s (Warning: row '%s' not found)"), *AssetRes.CanonicalPackagePath, *RowName);
	}
	else
	{
		Res.Message = FString::Printf(TEXT("Opened DataTable %s"), *AssetRes.CanonicalPackagePath);
	}
	return Res;
}

FHexNoteNavigateResult FHexNoteLinkResolver::NavigateTag(const FHexNoteParsedUri& Parsed)
{
	FHexNoteNavigateResult Res;

	const FString TagNameStr = Parsed.Path.TrimStartAndEnd();
	if (TagNameStr.IsEmpty())
	{
		Res.Error = TEXT("Empty GameplayTag name.");
		return Res;
	}

	const FName TagFName(*TagNameStr);
	const FGameplayTag Tag = UGameplayTagsManager::Get().RequestGameplayTag(TagFName, /*ErrorIfNotFound=*/false);

	if (FEditorDelegates::OnOpenReferenceViewer.IsBound())
	{
		TArray<FAssetIdentifier> AssetIdentifiers;
		AssetIdentifiers.Emplace(FGameplayTag::StaticStruct(), TagFName);
		FEditorDelegates::OnOpenReferenceViewer.Broadcast(AssetIdentifiers, FReferenceViewerParams());
	}

	Res.bOk = true;
	Res.ResolvedUri = BuildTagUri(TagNameStr);
	Res.Message = Tag.IsValid()
		? FString::Printf(TEXT("Opened Reference Viewer for GameplayTag '%s'"), *TagNameStr)
		: FString::Printf(TEXT("Opened Reference Viewer for GameplayTag '%s' (tag not registered in manager)"), *TagNameStr);
	return Res;
}
