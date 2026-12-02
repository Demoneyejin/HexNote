// Copyright HexNote. All Rights Reserved.

#include "HexNoteIntrospector.h"

#include "AssetRegistry/AssetRegistryModule.h"
#include "AssetRegistry/IAssetRegistry.h"
#include "ContentBrowserModule.h"
#include "Dom/JsonObject.h"
#include "Dom/JsonValue.h"
#include "EdGraph/EdGraph.h"
#include "EdGraph/EdGraphNode.h"
#include "EdGraphSchema_K2.h"
#include "Editor.h"
#include "Engine/Blueprint.h"
#include "Engine/DataTable.h"
#include "Engine/Selection.h"
#include "Engine/World.h"
#include "EngineUtils.h"
#include "GameplayTagContainer.h"
#include "GameplayTagsManager.h"
#include "GenericPlatform/GenericPlatformHttp.h"
#include "HAL/FileManager.h"
#include "IContentBrowserSingleton.h"
#include "IImageWrapperModule.h"
#include "ImageCore.h"
#include "LevelEditorViewport.h"
#include "Misc/App.h"
#include "Misc/Base64.h"
#include "Misc/DateTime.h"
#include "Misc/EngineVersion.h"
#include "Misc/FileHelper.h"
#include "Misc/ObjectThumbnail.h"
#include "Misc/PackageName.h"
#include "Misc/Paths.h"
#include "Modules/ModuleManager.h"
#include "ObjectTools.h"
#include "Serialization/JsonSerializer.h"
#include "Serialization/JsonWriter.h"
#include "SourceCodeNavigation.h"
#include "UnrealClient.h"
#include "UObject/UObjectIterator.h"
#include "WorldPartition/WorldPartition.h"
#include "WorldPartition/WorldPartitionActorDescInstance.h"
#include "WorldPartition/WorldPartitionHelpers.h"

#include "HexNoteLinkResolver.h"
#include "HexNoteSettings.h"

namespace
{
	FString SerializeJsonObject(const TSharedRef<FJsonObject>& Obj)
	{
		FString Out;
		TSharedRef<TJsonWriter<TCHAR, TCondensedJsonPrintPolicy<TCHAR>>> Writer =
			TJsonWriterFactory<TCHAR, TCondensedJsonPrintPolicy<TCHAR>>::Create(&Out);
		FJsonSerializer::Serialize(Obj, Writer);
		return Out;
	}

	bool CompressBGRA8ToPng(const void* PixelData, int32 Width, int32 Height, TArray<uint8>& OutPngBytes)
	{
		OutPngBytes.Reset();
		if (!PixelData || Width <= 0 || Height <= 0)
		{
			return false;
		}

		IImageWrapperModule& ImageWrapperModule = FModuleManager::LoadModuleChecked<IImageWrapperModule>(TEXT("ImageWrapper"));
		const FImageView ImageView(const_cast<void*>(PixelData), Width, Height, ERawImageFormat::BGRA8);
		TArray64<uint8> Compressed64;
		if (!ImageWrapperModule.CompressImage(Compressed64, EImageFormat::PNG, ImageView))
		{
			return false;
		}

		if (Compressed64.Num() <= 0 || Compressed64.Num() > MAX_int32)
		{
			return false;
		}

		OutPngBytes.SetNumUninitialized(static_cast<int32>(Compressed64.Num()));
		FMemory::Memcpy(OutPngBytes.GetData(), Compressed64.GetData(), Compressed64.Num());
		return true;
	}

	bool ContainsWholeWord(const FString& Line, const FString& Word)
	{
		if (Word.IsEmpty())
		{
			return false;
		}
		int32 Idx = Line.Find(Word, ESearchCase::IgnoreCase);
		while (Idx != INDEX_NONE)
		{
			const bool bLeftOk = (Idx == 0) || !(FChar::IsAlnum(Line[Idx - 1]) || Line[Idx - 1] == TEXT('_'));
			const int32 EndIdx = Idx + Word.Len();
			const bool bRightOk = (EndIdx >= Line.Len()) || !(FChar::IsAlnum(Line[EndIdx]) || Line[EndIdx] == TEXT('_'));
			if (bLeftOk && bRightOk)
			{
				return true;
			}
			Idx = Line.Find(Word, ESearchCase::IgnoreCase, ESearchDir::FromStart, Idx + 1);
		}
		return false;
	}

	FString ToProjectRelativePath(const FString& AbsolutePath)
	{
		FString ProjectRoot = FPaths::ConvertRelativePathToFull(FPaths::ProjectDir());
		FPaths::NormalizeDirectoryName(ProjectRoot);
		if (!ProjectRoot.EndsWith(TEXT("/")))
		{
			ProjectRoot += TEXT("/");
		}

		FString Full = FPaths::ConvertRelativePathToFull(AbsolutePath);
		FPaths::NormalizeFilename(Full);
		if (Full.StartsWith(ProjectRoot, ESearchCase::IgnoreCase))
		{
			return Full.Mid(ProjectRoot.Len());
		}
		return FString();
	}
}

FString FHexNoteIntrospector::MakeErrorJson(const FString& ErrorMessage)
{
	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	Obj->SetBoolField(TEXT("ok"), false);
	Obj->SetStringField(TEXT("error"), ErrorMessage);
	return SerializeJsonObject(Obj);
}

FString FHexNoteIntrospector::BuildStatusJson(int32 HttpPort)
{
	check(IsInGameThread());

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetBoolField(TEXT("connected"), true);
	Root->SetStringField(TEXT("projectName"), FApp::GetProjectName());

	FString UProjectPath = FPaths::GetProjectFilePath();
	if (!UProjectPath.IsEmpty())
	{
		UProjectPath = FPaths::ConvertRelativePathToFull(UProjectPath);
		FPaths::NormalizeFilename(UProjectPath);
	}
	Root->SetStringField(TEXT("uprojectPath"), UProjectPath);

	const FEngineVersion& EngineVer = FEngineVersion::Current();
	Root->SetStringField(TEXT("engineVersion"), FString::Printf(TEXT("%d.%d.%d"), EngineVer.GetMajor(), EngineVer.GetMinor(), EngineVer.GetPatch()));

	FString ActiveMap;
	if (GEditor)
	{
		if (UWorld* World = GEditor->GetEditorWorldContext().World())
		{
			ActiveMap = World->GetOutermost()->GetName();
		}
	}
	Root->SetStringField(TEXT("activeMap"), ActiveMap);

	const UHexNoteSettings* Settings = UHexNoteSettings::Get();
	Root->SetStringField(TEXT("workspaceDriveFolderId"), Settings ? Settings->WorkspaceDriveFolderId : FString());
	Root->SetNumberField(TEXT("httpPort"), HttpPort);

	// Selected Content Browser assets
	TArray<TSharedPtr<FJsonValue>> SelectedAssetsArr;
	if (FModuleManager::Get().IsModuleLoaded(TEXT("ContentBrowser")))
	{
		FContentBrowserModule& CBModule = FModuleManager::GetModuleChecked<FContentBrowserModule>(TEXT("ContentBrowser"));
		TArray<FAssetData> SelectedAssets;
		CBModule.Get().GetSelectedAssets(SelectedAssets);
		for (const FAssetData& Asset : SelectedAssets)
		{
			SelectedAssetsArr.Add(MakeShared<FJsonValueString>(Asset.PackageName.ToString()));
		}
	}
	Root->SetArrayField(TEXT("selectedAssets"), SelectedAssetsArr);

	// Selected Level Editor actors
	TArray<TSharedPtr<FJsonValue>> SelectedActorsArr;
	if (GEditor && GEditor->GetSelectedActors())
	{
		for (FSelectionIterator It(*GEditor->GetSelectedActors()); It; ++It)
		{
			if (const AActor* Actor = Cast<AActor>(*It))
			{
				TSharedRef<FJsonObject> ActorObj = MakeShared<FJsonObject>();
				ActorObj->SetStringField(TEXT("label"), Actor->GetActorLabel());
				ActorObj->SetStringField(TEXT("guid"), Actor->GetActorGuid().ToString(EGuidFormats::Digits));
				ActorObj->SetStringField(TEXT("class"), Actor->GetClass() ? Actor->GetClass()->GetName() : TEXT("Actor"));
				ActorObj->SetStringField(TEXT("uri"), FHexNoteLinkResolver::BuildActorUri(Actor));
				SelectedActorsArr.Add(MakeShared<FJsonValueObject>(ActorObj));
			}
		}
	}
	Root->SetArrayField(TEXT("selectedActors"), SelectedActorsArr);

	return SerializeJsonObject(Root);
}

FString FHexNoteIntrospector::BuildNavigateJson(FHexNoteLinkResolver& Resolver, const FString& Uri)
{
	check(IsInGameThread());

	const FHexNoteNavigateResult Res = Resolver.NavigateUri(Uri);
	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetBoolField(TEXT("ok"), Res.bOk);
	if (Res.bOk)
	{
		Root->SetStringField(TEXT("message"), Res.Message);
		Root->SetStringField(TEXT("resolvedUri"), Res.ResolvedUri);
	}
	else
	{
		Root->SetStringField(TEXT("error"), Res.Error);
	}
	return SerializeJsonObject(Root);
}

FString FHexNoteIntrospector::SearchAssetsJson(const FString& Query, const FString& ClassFilter, int32 Limit)
{
	check(IsInGameThread());

	const int32 EffectiveLimit = FMath::Clamp(Limit <= 0 ? 25 : Limit, 1, 200);
	const FString CleanQuery = Query.TrimStartAndEnd();
	const FString CleanClass = ClassFilter.TrimStartAndEnd();

	IAssetRegistry& AssetRegistry = FModuleManager::LoadModuleChecked<FAssetRegistryModule>(TEXT("AssetRegistry")).Get();

	TArray<FAssetData> AllAssets;
	AssetRegistry.GetAssetsByPath(TEXT("/Game"), AllAssets, /*bRecursive=*/true);

	struct FScoredAsset
	{
		FAssetData Data;
		int32 Score = 0;
	};
	TArray<FScoredAsset> Matches;
	Matches.Reserve(64);

	for (const FAssetData& Asset : AllAssets)
	{
		if (Asset.IsRedirector())
		{
			continue;
		}

		const FString ClassName = Asset.AssetClassPath.GetAssetName().ToString();
		if (!CleanClass.IsEmpty() && !ClassName.Contains(CleanClass, ESearchCase::IgnoreCase))
		{
			continue;
		}

		const FString AssetName = Asset.AssetName.ToString();
		const FString PackageName = Asset.PackageName.ToString();

		int32 Score = 0;
		if (CleanQuery.IsEmpty())
		{
			Score = 10;
		}
		else if (AssetName.Equals(CleanQuery, ESearchCase::IgnoreCase))
		{
			Score = 100;
		}
		else if (AssetName.StartsWith(CleanQuery, ESearchCase::IgnoreCase))
		{
			Score = 75;
		}
		else if (AssetName.Contains(CleanQuery, ESearchCase::IgnoreCase))
		{
			Score = 50;
		}
		else if (PackageName.Contains(CleanQuery, ESearchCase::IgnoreCase))
		{
			Score = 25;
		}
		else
		{
			continue;
		}

		Matches.Add({ Asset, Score });
	}

	Matches.Sort([](const FScoredAsset& A, const FScoredAsset& B)
	{
		if (A.Score != B.Score)
		{
			return A.Score > B.Score;
		}
		return A.Data.AssetName.LexicalLess(B.Data.AssetName);
	});

	TArray<TSharedPtr<FJsonValue>> AssetsArr;
	const int32 Count = FMath::Min(Matches.Num(), EffectiveLimit);
	AssetsArr.Reserve(Count);

	for (int32 i = 0; i < Count; ++i)
	{
		const FAssetData& Asset = Matches[i].Data;
		const FString PkgName = Asset.PackageName.ToString();

		TSharedRef<FJsonObject> Item = MakeShared<FJsonObject>();
		Item->SetStringField(TEXT("name"), Asset.AssetName.ToString());
		Item->SetStringField(TEXT("path"), PkgName);
		Item->SetStringField(TEXT("packagePath"), Asset.PackagePath.ToString());
		Item->SetStringField(TEXT("class"), Asset.AssetClassPath.GetAssetName().ToString());
		Item->SetStringField(TEXT("uri"), FHexNoteLinkResolver::BuildAssetUri(PkgName));
		AssetsArr.Add(MakeShared<FJsonValueObject>(Item));
	}

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetArrayField(TEXT("assets"), AssetsArr);
	return SerializeJsonObject(Root);
}

FString FHexNoteIntrospector::SearchActorsJson(const FString& Query, const FString& LevelFilter, int32 Limit)
{
	check(IsInGameThread());

	const int32 EffectiveLimit = FMath::Clamp(Limit <= 0 ? 25 : Limit, 1, 200);
	const FString CleanQuery = Query.TrimStartAndEnd();
	const FString CleanLevel = LevelFilter.TrimStartAndEnd();

	TArray<TSharedPtr<FJsonValue>> ActorsArr;

	UWorld* World = GEditor ? GEditor->GetEditorWorldContext().World() : nullptr;
	if (World)
	{
		const FString MapPkg = World->GetOutermost()->GetName();
		const bool bLevelMatches = CleanLevel.IsEmpty() || MapPkg.Contains(CleanLevel, ESearchCase::IgnoreCase);

		if (bLevelMatches)
		{
			TSet<FGuid> SeenGuids;

			// 1. Loaded actors in current editor world
			for (TActorIterator<AActor> It(World); It; ++It)
			{
				if (ActorsArr.Num() >= EffectiveLimit)
				{
					break;
				}
				const AActor* Actor = *It;
				if (!IsValid(Actor))
				{
					continue;
				}

				const FString Label = Actor->GetActorLabel();
				const FString Name = Actor->GetName();
				const FString ClassName = Actor->GetClass() ? Actor->GetClass()->GetName() : TEXT("Actor");

				if (!CleanQuery.IsEmpty()
					&& !Label.Contains(CleanQuery, ESearchCase::IgnoreCase)
					&& !Name.Contains(CleanQuery, ESearchCase::IgnoreCase)
					&& !ClassName.Contains(CleanQuery, ESearchCase::IgnoreCase))
				{
					continue;
				}

				const FGuid ActorGuid = Actor->GetActorGuid();
				if (ActorGuid.IsValid())
				{
					SeenGuids.Add(ActorGuid);
				}

				TSharedRef<FJsonObject> Item = MakeShared<FJsonObject>();
				Item->SetStringField(TEXT("label"), Label);
				Item->SetStringField(TEXT("name"), Name);
				Item->SetStringField(TEXT("guid"), ActorGuid.ToString(EGuidFormats::Digits));
				Item->SetStringField(TEXT("class"), ClassName);
				Item->SetStringField(TEXT("mapPath"), MapPkg);
				Item->SetBoolField(TEXT("loaded"), true);
				Item->SetStringField(TEXT("uri"), FHexNoteLinkResolver::BuildActorUri(MapPkg, ActorGuid, Label));
				ActorsArr.Add(MakeShared<FJsonValueObject>(Item));
			}

			// 2. Unloaded World Partition / OFPA actor descriptors (safe null check!)
			if (ActorsArr.Num() < EffectiveLimit)
			{
				if (UWorldPartition* WorldPartition = World->GetWorldPartition())
				{
					FWorldPartitionHelpers::ForEachActorDescInstance(WorldPartition,
						[&](const FWorldPartitionActorDescInstance* Desc) -> bool
						{
							if (ActorsArr.Num() >= EffectiveLimit)
							{
								return false;
							}
							if (!Desc || SeenGuids.Contains(Desc->GetGuid()))
							{
								return true;
							}

							const FString Label = Desc->GetActorLabelOrName().ToString();
							const FString Name = Desc->GetActorNameString();
							const FString ClassName = Desc->GetDisplayClassNameString();

							if (!CleanQuery.IsEmpty()
								&& !Label.Contains(CleanQuery, ESearchCase::IgnoreCase)
								&& !Name.Contains(CleanQuery, ESearchCase::IgnoreCase)
								&& !ClassName.Contains(CleanQuery, ESearchCase::IgnoreCase))
							{
								return true;
							}

							SeenGuids.Add(Desc->GetGuid());

							TSharedRef<FJsonObject> Item = MakeShared<FJsonObject>();
							Item->SetStringField(TEXT("label"), Label);
							Item->SetStringField(TEXT("name"), Name);
							Item->SetStringField(TEXT("guid"), Desc->GetGuid().ToString(EGuidFormats::Digits));
							Item->SetStringField(TEXT("class"), ClassName);
							Item->SetStringField(TEXT("mapPath"), MapPkg);
							Item->SetBoolField(TEXT("loaded"), Desc->IsLoaded());
							Item->SetStringField(TEXT("uri"), FHexNoteLinkResolver::BuildActorUri(MapPkg, Desc->GetGuid(), Label));
							ActorsArr.Add(MakeShared<FJsonValueObject>(Item));
							return true;
						});
				}
			}
		}
	}

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetArrayField(TEXT("actors"), ActorsArr);
	return SerializeJsonObject(Root);
}

FString FHexNoteIntrospector::InspectBlueprintJson(const FString& AssetPath)
{
	check(IsInGameThread());

	const FHexNoteAssetResolution Res = FHexNoteLinkResolver::ResolveAssetPath(AssetPath);
	if (!Res.bFound)
	{
		return MakeErrorJson(Res.Reason);
	}

	UObject* Asset = Res.AssetData.GetAsset();
	if (!Asset)
	{
		return MakeErrorJson(FString::Printf(TEXT("Failed to load asset: %s"), *Res.CanonicalPackagePath));
	}

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetStringField(TEXT("path"), Res.CanonicalPackagePath);
	Root->SetStringField(TEXT("class"), Asset->GetClass() ? Asset->GetClass()->GetName() : TEXT("Object"));

	TArray<TSharedPtr<FJsonValue>> VariablesArr;
	TArray<TSharedPtr<FJsonValue>> FunctionsArr;

	if (UBlueprint* Blueprint = Cast<UBlueprint>(Asset))
	{
		Root->SetStringField(TEXT("parentClass"), Blueprint->ParentClass ? Blueprint->ParentClass->GetName() : TEXT(""));

		for (const FBPVariableDescription& Var : Blueprint->NewVariables)
		{
			TSharedRef<FJsonObject> VarObj = MakeShared<FJsonObject>();
			VarObj->SetStringField(TEXT("name"), Var.VarName.ToString());
			VarObj->SetStringField(TEXT("type"), UEdGraphSchema_K2::TypeToText(Var.VarType).ToString());
			VariablesArr.Add(MakeShared<FJsonValueObject>(VarObj));
		}

		for (UEdGraph* FuncGraph : Blueprint->FunctionGraphs)
		{
			if (!FuncGraph)
			{
				continue;
			}
			TSharedRef<FJsonObject> FuncObj = MakeShared<FJsonObject>();
			FuncObj->SetStringField(TEXT("name"), FuncGraph->GetName());
			FuncObj->SetStringField(TEXT("graph"), FuncGraph->GetName());
			FunctionsArr.Add(MakeShared<FJsonValueObject>(FuncObj));
		}
	}
	else
	{
		Root->SetStringField(TEXT("parentClass"), TEXT(""));
	}

	TArray<UEdGraph*> AllGraphs;
	FHexNoteLinkResolver::CollectAssetGraphs(Asset, AllGraphs);

	TArray<TSharedPtr<FJsonValue>> GraphsArr;
	for (UEdGraph* Graph : AllGraphs)
	{
		if (!Graph)
		{
			continue;
		}
		TSharedRef<FJsonObject> GraphObj = MakeShared<FJsonObject>();
		GraphObj->SetStringField(TEXT("name"), Graph->GetName());

		TArray<TSharedPtr<FJsonValue>> NodesArr;
		for (UEdGraphNode* Node : Graph->Nodes)
		{
			if (!Node)
			{
				continue;
			}
			TSharedRef<FJsonObject> NodeObj = MakeShared<FJsonObject>();
			NodeObj->SetStringField(TEXT("guid"), Node->NodeGuid.ToString(EGuidFormats::Digits));
			NodeObj->SetStringField(TEXT("title"), Node->GetNodeTitle(ENodeTitleType::ListView).ToString());
			NodeObj->SetStringField(TEXT("class"), Node->GetClass() ? Node->GetClass()->GetName() : TEXT("EdGraphNode"));
			NodeObj->SetStringField(TEXT("comment"), Node->NodeComment);
			NodeObj->SetStringField(TEXT("uri"), FHexNoteLinkResolver::BuildBpNodeUri(Res.CanonicalPackagePath, Graph->GetName(), Node->NodeGuid));
			NodesArr.Add(MakeShared<FJsonValueObject>(NodeObj));
		}

		GraphObj->SetArrayField(TEXT("nodes"), NodesArr);
		GraphsArr.Add(MakeShared<FJsonValueObject>(GraphObj));
	}

	Root->SetArrayField(TEXT("variables"), VariablesArr);
	Root->SetArrayField(TEXT("functions"), FunctionsArr);
	Root->SetArrayField(TEXT("graphs"), GraphsArr);
	return SerializeJsonObject(Root);
}

FString FHexNoteIntrospector::SearchCppJson(const FString& Query, const FString& Symbol, int32 Limit)
{
	check(IsInGameThread());

	const int32 EffectiveLimit = FMath::Clamp(Limit <= 0 ? 25 : Limit, 1, 200);
	const FString CleanQuery = Query.TrimStartAndEnd();
	const FString CleanSymbol = Symbol.TrimStartAndEnd();
	const FString SearchTerm = !CleanSymbol.IsEmpty() ? CleanSymbol : CleanQuery;

	TArray<TSharedPtr<FJsonValue>> ResultsArr;
	TSet<FString> DedupeKeys;

	auto AddResult = [&](const FString& RelFile, const FString& FoundSymbol, const FString& UClassName, int32 Line)
	{
		if (ResultsArr.Num() >= EffectiveLimit || RelFile.IsEmpty())
		{
			return;
		}
		const FString Key = FString::Printf(TEXT("%s|%s|%d"), *RelFile.ToLower(), *FoundSymbol, Line);
		if (DedupeKeys.Contains(Key))
		{
			return;
		}
		DedupeKeys.Add(Key);

		TSharedRef<FJsonObject> Item = MakeShared<FJsonObject>();
		Item->SetStringField(TEXT("file"), RelFile);
		Item->SetStringField(TEXT("symbol"), FoundSymbol);
		Item->SetStringField(TEXT("uclass"), UClassName);
		Item->SetNumberField(TEXT("line"), Line);
		Item->SetStringField(TEXT("uri"), FHexNoteLinkResolver::BuildCppUri(RelFile, FoundSymbol, UClassName, Line));
		ResultsArr.Add(MakeShared<FJsonValueObject>(Item));
	};

	// 1. Project UClass reflection matches (gives exact UClass + header path)
	if (!SearchTerm.IsEmpty())
	{
		for (TObjectIterator<UClass> It; It && ResultsArr.Num() < EffectiveLimit; ++It)
		{
			const UClass* Cls = *It;
			if (!Cls || !Cls->HasAnyClassFlags(CLASS_Native))
			{
				continue;
			}

			FString HeaderAbsPath;
			if (!FSourceCodeNavigation::FindClassHeaderPath(Cls, HeaderAbsPath))
			{
				continue;
			}

			const FString RelHeader = ToProjectRelativePath(HeaderAbsPath);
			if (RelHeader.IsEmpty())
			{
				// Skip engine classes outside this project
				continue;
			}

			const FString FullCppClassName = FString::Printf(TEXT("%s%s"), Cls->GetPrefixCPP(), *Cls->GetName());
			if (FullCppClassName.Contains(SearchTerm, ESearchCase::IgnoreCase)
				|| Cls->GetName().Contains(SearchTerm, ESearchCase::IgnoreCase))
			{
				AddResult(RelHeader, FullCppClassName, Cls->GetName(), 1);
			}

			// Check UFunctions declared directly on this project class
			for (TFieldIterator<UFunction> FuncIt(Cls, EFieldIteratorFlags::ExcludeSuper); FuncIt && ResultsArr.Num() < EffectiveLimit; ++FuncIt)
			{
				const UFunction* Func = *FuncIt;
				if (Func && Func->GetName().Contains(SearchTerm, ESearchCase::IgnoreCase))
				{
					AddResult(RelHeader, Func->GetName(), Cls->GetName(), 1);
				}
			}
		}
	}

	// 2. Scan FPaths::GameSourceDir() for matching source files and symbol lines
	const FString SourceDir = FPaths::ConvertRelativePathToFull(FPaths::GameSourceDir());
	if (FPaths::DirectoryExists(SourceDir) && ResultsArr.Num() < EffectiveLimit)
	{
		TArray<FString> AllSourceFiles;
		IFileManager::Get().FindFilesRecursive(AllSourceFiles, *SourceDir, TEXT("*"), /*Files=*/true, /*Directories=*/false);
		AllSourceFiles.Sort();

		for (const FString& AbsFile : AllSourceFiles)
		{
			if (ResultsArr.Num() >= EffectiveLimit)
			{
				break;
			}

			const FString Ext = FPaths::GetExtension(AbsFile).ToLower();
			if (Ext != TEXT("h") && Ext != TEXT("hpp") && Ext != TEXT("cpp") && Ext != TEXT("cs"))
			{
				continue;
			}

			const FString RelFile = ToProjectRelativePath(AbsFile);
			if (RelFile.IsEmpty())
			{
				continue;
			}

			const FString BaseName = FPaths::GetBaseFilename(AbsFile);

			// Empty query -> list project source files
			if (SearchTerm.IsEmpty())
			{
				AddResult(RelFile, BaseName, TEXT(""), 1);
				continue;
			}

			// File name match
			if (!CleanQuery.IsEmpty() && RelFile.Contains(CleanQuery, ESearchCase::IgnoreCase) && CleanSymbol.IsEmpty())
			{
				AddResult(RelFile, BaseName, TEXT(""), 1);
			}

			// Content symbol scan
			TArray<FString> Lines;
			if (!FFileHelper::LoadFileToStringArray(Lines, *AbsFile))
			{
				continue;
			}

			int32 MatchesInFile = 0;
			for (int32 i = 0; i < Lines.Num() && ResultsArr.Num() < EffectiveLimit && MatchesInFile < 3; ++i)
			{
				const FString& Line = Lines[i];
				const FString Trimmed = Line.TrimStart();
				if (Trimmed.StartsWith(TEXT("//")) || Trimmed.StartsWith(TEXT("*")) || Trimmed.StartsWith(TEXT("#include")))
				{
					continue;
				}

				if (ContainsWholeWord(Line, SearchTerm))
				{
					AddResult(RelFile, SearchTerm, TEXT(""), i + 1);
					++MatchesInFile;
				}
			}
		}
	}

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetArrayField(TEXT("results"), ResultsArr);
	return SerializeJsonObject(Root);
}

FString FHexNoteIntrospector::ValidateLinksJson(const TArray<FString>& Uris)
{
	check(IsInGameThread());

	IAssetRegistry& AssetRegistry = FModuleManager::LoadModuleChecked<FAssetRegistryModule>(TEXT("AssetRegistry")).Get();
	UWorld* CurrentWorld = GEditor ? GEditor->GetEditorWorldContext().World() : nullptr;

	// Lazily fetch /Game assets once across the entire batch when fuzzy suggestions are needed
	TArray<FAssetData> CachedGameAssets;
	bool bLoadedGameAssets = false;
	auto GetAllGameAssets = [&]() -> const TArray<FAssetData>&
	{
		if (!bLoadedGameAssets)
		{
			AssetRegistry.GetAssetsByPath(TEXT("/Game"), CachedGameAssets, /*bRecursive=*/true);
			bLoadedGameAssets = true;
		}
		return CachedGameAssets;
	};

	TArray<TSharedPtr<FJsonValue>> ResultsArr;
	ResultsArr.Reserve(Uris.Num());

	for (const FString& RawUri : Uris)
	{
		TSharedRef<FJsonObject> Entry = MakeShared<FJsonObject>();
		Entry->SetStringField(TEXT("uri"), RawUri);

		bool bValid = false;
		FString RedirectUri;
		FString Suggestion;
		FString Reason;

		const FHexNoteParsedUri Parsed = FHexNoteLinkResolver::ParseUri(RawUri);
		if (!Parsed.bValid)
		{
			Reason = TEXT("Malformed ue:// URI");
		}
		else if (Parsed.Type == TEXT("asset"))
		{
			const FHexNoteAssetResolution Res = FHexNoteLinkResolver::ResolveAssetPath(Parsed.Path);
			const FString ActionParam = Parsed.GetParam(TEXT("action"));
			if (Res.bFound && !Res.bWasRedirected)
			{
				bValid = true;
			}
			else if (Res.bFound && Res.bWasRedirected)
			{
				bValid = false;
				RedirectUri = FHexNoteLinkResolver::BuildAssetUri(Res.CanonicalPackagePath, ActionParam);
				Reason = Res.Reason;
			}
			else
			{
				bValid = false;
				Reason = Res.Reason;

				// Fuzzy suggestion: search for asset with same short name anywhere in /Game
				const FString ShortName = FPackageName::GetShortName(FHexNoteLinkResolver::NormalizePackagePath(Parsed.Path));
				if (!ShortName.IsEmpty())
				{
					for (const FAssetData& Candidate : GetAllGameAssets())
					{
						if (!Candidate.IsRedirector() && Candidate.AssetName.ToString().Equals(ShortName, ESearchCase::IgnoreCase))
						{
							Suggestion = FHexNoteLinkResolver::BuildAssetUri(Candidate.PackageName.ToString(), ActionParam);
							break;
						}
					}
				}
			}
		}
		else if (Parsed.Type == TEXT("folder"))
		{
			const FString FolderPath = FHexNoteLinkResolver::NormalizePackagePath(Parsed.Path);
			bValid = !FolderPath.IsEmpty() && AssetRegistry.PathExists(FName(*FolderPath));
			if (!bValid)
			{
				Reason = FString::Printf(TEXT("Folder not found: %s"), *FolderPath);
			}
		}
		else if (Parsed.Type == TEXT("camera"))
		{
			const FString MapPath = FHexNoteLinkResolver::NormalizePackagePath(Parsed.Path);
			const FHexNoteAssetResolution MapRes = FHexNoteLinkResolver::ResolveAssetPath(MapPath);
			if (MapRes.bFound && !MapRes.bWasRedirected)
			{
				bValid = true;
			}
			else if (MapRes.bFound && MapRes.bWasRedirected)
			{
				bValid = false;
				TArray<FString> QueryParts;
				const FString Loc = Parsed.GetParam(TEXT("loc"));
				const FString Rot = Parsed.GetParam(TEXT("rot"));
				const FString Layers = Parsed.GetParam(TEXT("layers"));
				if (!Loc.IsEmpty())
				{
					QueryParts.Add(FString::Printf(TEXT("loc=%s"), *Loc));
				}
				if (!Rot.IsEmpty())
				{
					QueryParts.Add(FString::Printf(TEXT("rot=%s"), *Rot));
				}
				if (!Layers.IsEmpty())
				{
					QueryParts.Add(FString::Printf(TEXT("layers=%s"), *FGenericPlatformHttp::UrlEncode(Layers)));
				}
				RedirectUri = FString::Printf(TEXT("ue://camera/%s"), *FHexNoteLinkResolver::StripLeadingSlash(MapRes.CanonicalPackagePath));
				if (QueryParts.Num() > 0)
				{
					RedirectUri += TEXT("?") + FString::Join(QueryParts, TEXT("&"));
				}
				Reason = MapRes.Reason;
			}
			else if (FPackageName::DoesPackageExist(MapPath))
			{
				bValid = true;
			}
			else
			{
				Reason = FString::Printf(TEXT("Map not found: %s"), *MapPath);
			}
		}
		else if (Parsed.Type == TEXT("actor"))
		{
			const FString MapPath = FHexNoteLinkResolver::NormalizePackagePath(Parsed.Path);
			const FHexNoteAssetResolution MapRes = FHexNoteLinkResolver::ResolveAssetPath(MapPath);
			const bool bMapExists = MapRes.bFound || FPackageName::DoesPackageExist(MapPath);
			auto BuildRedirectedActorUri = [&Parsed](const FString& CanonicalMap) -> FString
			{
				const FString GuidParam = Parsed.GetParam(TEXT("guid"));
				const FString LabelParam = Parsed.GetParam(TEXT("label"));
				TArray<FString> QueryParts;
				if (!GuidParam.IsEmpty())
				{
					QueryParts.Add(FString::Printf(TEXT("guid=%s"), *FGenericPlatformHttp::UrlEncode(GuidParam)));
				}
				if (!LabelParam.IsEmpty())
				{
					QueryParts.Add(FString::Printf(TEXT("label=%s"), *FGenericPlatformHttp::UrlEncode(LabelParam)));
				}
				FString Out = FString::Printf(TEXT("ue://actor/%s"), *FHexNoteLinkResolver::StripLeadingSlash(CanonicalMap));
				if (QueryParts.Num() > 0)
				{
					Out += TEXT("?") + FString::Join(QueryParts, TEXT("&"));
				}
				return Out;
			};

			if (!bMapExists)
			{
				bValid = false;
				Reason = FString::Printf(TEXT("Map not found: %s"), *MapPath);
			}
			else if (CurrentWorld && CurrentWorld->GetOutermost()->GetName().Equals(MapRes.bFound ? MapRes.CanonicalPackagePath : MapPath, ESearchCase::IgnoreCase))
			{
				const FString GuidStr = Parsed.GetParam(TEXT("guid"));
				const FString LabelStr = Parsed.GetParam(TEXT("label"));
				FGuid TargetGuid;
				const bool bHasGuid = !GuidStr.IsEmpty() && FGuid::Parse(GuidStr, TargetGuid);

				bool bFoundActor = false;
				if (bHasGuid)
				{
					for (TActorIterator<AActor> It(CurrentWorld); It; ++It)
					{
						if (IsValid(*It) && (*It)->GetActorGuid() == TargetGuid)
						{
							bFoundActor = true;
							break;
						}
					}
					if (!bFoundActor)
					{
						if (UWorldPartition* WP = CurrentWorld->GetWorldPartition())
						{
							if (WP->GetActorDescInstance(TargetGuid) != nullptr)
							{
								bFoundActor = true;
							}
						}
					}
				}

				if (bFoundActor)
				{
					if (MapRes.bWasRedirected)
					{
						bValid = false;
						RedirectUri = BuildRedirectedActorUri(MapRes.CanonicalPackagePath);
						Reason = MapRes.Reason;
					}
					else
					{
						bValid = true;
					}
				}
				else
				{
					bValid = false;
					Reason = FString::Printf(TEXT("Actor GUID %s not found in current level"), *GuidStr);

					// Try label fallback for suggestion
					if (!LabelStr.IsEmpty())
					{
						for (TActorIterator<AActor> It(CurrentWorld); It; ++It)
						{
							if (IsValid(*It) && (*It)->GetActorLabel().Equals(LabelStr, ESearchCase::IgnoreCase))
							{
								Suggestion = FHexNoteLinkResolver::BuildActorUri(*It);
								break;
							}
						}
					}
				}
			}
			else
			{
				// Map exists on disk, another level is currently open; avoid force-loading maps during validation
				bValid = !MapRes.bWasRedirected;
				if (MapRes.bWasRedirected)
				{
					RedirectUri = BuildRedirectedActorUri(MapRes.CanonicalPackagePath);
					Reason = MapRes.Reason;
				}
				else
				{
					Reason = TEXT("Map exists (actor GUID verified when map is open)");
				}
			}
		}
		else if (Parsed.Type == TEXT("bp-node"))
		{
			const FHexNoteAssetResolution AssetRes = FHexNoteLinkResolver::ResolveAssetPath(Parsed.Path);
			if (!AssetRes.bFound)
			{
				bValid = false;
				Reason = AssetRes.Reason;
			}
			else
			{
				const FString NodeGuidStr = Parsed.GetParam(TEXT("node"));
				const FString GraphParam = Parsed.GetParam(TEXT("graph"));
				FGuid TargetGuid;
				const bool bHasGuid = !NodeGuidStr.IsEmpty() && FGuid::Parse(NodeGuidStr, TargetGuid);

				UObject* Asset = AssetRes.AssetData.GetAsset();
				if (!Asset)
				{
					bValid = false;
					Reason = FString::Printf(TEXT("Failed to load asset: %s"), *AssetRes.CanonicalPackagePath);
				}
				else if (!bHasGuid)
				{
					bValid = !AssetRes.bWasRedirected;
					if (AssetRes.bWasRedirected)
					{
						RedirectUri = FHexNoteLinkResolver::BuildAssetUri(AssetRes.CanonicalPackagePath);
						Reason = AssetRes.Reason;
					}
				}
				else
				{
					TArray<UEdGraph*> Graphs;
					FHexNoteLinkResolver::CollectAssetGraphs(Asset, Graphs);
					UEdGraph* FoundGraph = nullptr;
					for (UEdGraph* Graph : Graphs)
					{
						if (!Graph)
						{
							continue;
						}
						for (UEdGraphNode* Node : Graph->Nodes)
						{
							if (Node && Node->NodeGuid == TargetGuid)
							{
								FoundGraph = Graph;
								break;
							}
						}
						if (FoundGraph)
						{
							break;
						}
					}

					if (FoundGraph)
					{
						if (AssetRes.bWasRedirected)
						{
							bValid = false;
							RedirectUri = FHexNoteLinkResolver::BuildBpNodeUri(AssetRes.CanonicalPackagePath, FoundGraph->GetName(), TargetGuid);
							Reason = AssetRes.Reason;
						}
						else
						{
							bValid = true;
						}
					}
					else
					{
						bValid = false;
						Reason = FString::Printf(TEXT("Blueprint node GUID %s not found in %s (graph=%s)"),
							*NodeGuidStr, *AssetRes.CanonicalPackagePath, *GraphParam);
					}
				}
			}
		}
		else if (Parsed.Type == TEXT("cpp"))
		{
			FString FullPath;
			FString PathErr;
			if (!FHexNoteLinkResolver::ResolveSafeProjectFilePath(Parsed.Path, FullPath, PathErr))
			{
				bValid = false;
				Reason = PathErr;
			}
			else if (!FPaths::FileExists(FullPath))
			{
				bValid = false;
				Reason = FString::Printf(TEXT("Source file not found: %s"), *Parsed.Path);
			}
			else
			{
				const FString SymbolParam = Parsed.GetParam(TEXT("symbol"));
				if (SymbolParam.IsEmpty())
				{
					bValid = true;
				}
				else
				{
					FString Contents;
					if (FFileHelper::LoadFileToString(Contents, *FullPath) && ContainsWholeWord(Contents, SymbolParam))
					{
						bValid = true;
					}
					else
					{
						bValid = false;
						Reason = FString::Printf(TEXT("Symbol '%s' not found in %s"), *SymbolParam, *Parsed.Path);
					}
				}
			}
		}
		else if (Parsed.Type == TEXT("datatable"))
		{
			const FHexNoteAssetResolution AssetRes = FHexNoteLinkResolver::ResolveAssetPath(Parsed.Path);
			if (!AssetRes.bFound)
			{
				bValid = false;
				Reason = AssetRes.Reason;
			}
			else if (AssetRes.bWasRedirected)
			{
				bValid = false;
				RedirectUri = FHexNoteLinkResolver::BuildDataTableUri(AssetRes.CanonicalPackagePath, Parsed.GetParam(TEXT("row")));
				Reason = AssetRes.Reason;
			}
			else
			{
				const FString RowName = Parsed.GetParam(TEXT("row"));
				if (RowName.IsEmpty())
				{
					bValid = true;
				}
				else if (UDataTable* DT = Cast<UDataTable>(AssetRes.AssetData.GetAsset()))
				{
					bValid = DT->GetRowNames().Contains(FName(*RowName));
					if (!bValid)
					{
						Reason = FString::Printf(TEXT("Row '%s' not found in DataTable %s"), *RowName, *AssetRes.CanonicalPackagePath);
					}
				}
				else
				{
					bValid = false;
					Reason = FString::Printf(TEXT("Asset is not a UDataTable: %s"), *AssetRes.CanonicalPackagePath);
				}
			}
		}
		else if (Parsed.Type == TEXT("tag"))
		{
			const FString TagName = Parsed.Path.TrimStartAndEnd();
			const FGameplayTag Tag = UGameplayTagsManager::Get().RequestGameplayTag(FName(*TagName), /*ErrorIfNotFound=*/false);
			bValid = Tag.IsValid();
			if (!bValid)
			{
				Reason = FString::Printf(TEXT("GameplayTag not registered: %s"), *TagName);
			}
		}
		else
		{
			Reason = FString::Printf(TEXT("Unknown ue:// type: %s"), *Parsed.Type);
		}

		Entry->SetBoolField(TEXT("valid"), bValid);
		Entry->SetStringField(TEXT("redirectUri"), RedirectUri);
		Entry->SetStringField(TEXT("suggestion"), Suggestion);
		Entry->SetStringField(TEXT("reason"), Reason);
		ResultsArr.Add(MakeShared<FJsonValueObject>(Entry));
	}

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetArrayField(TEXT("results"), ResultsArr);
	return SerializeJsonObject(Root);
}

bool FHexNoteIntrospector::GetAssetThumbnailPng(const FString& AssetPath, TArray<uint8>& OutPngBytes, FString& OutError)
{
	check(IsInGameThread());
	OutPngBytes.Reset();
	OutError.Empty();

	const FHexNoteAssetResolution Res = FHexNoteLinkResolver::ResolveAssetPath(AssetPath);
	if (!Res.bFound)
	{
		OutError = Res.Reason;
		return false;
	}

	FObjectThumbnail Thumbnail;
	bool bHasThumb = ThumbnailTools::LoadThumbnailFromPackage(Res.AssetData, Thumbnail)
		&& Thumbnail.GetImageWidth() > 0
		&& Thumbnail.GetImageHeight() > 0;

	if (!bHasThumb)
	{
		if (UObject* Obj = Res.AssetData.GetAsset())
		{
			if (const FObjectThumbnail* Cached = ThumbnailTools::GetThumbnailForObject(Obj))
			{
				if (Cached->GetImageWidth() > 0 && Cached->GetImageHeight() > 0)
				{
					Thumbnail = *Cached;
					bHasThumb = true;
				}
			}

			if (!bHasThumb)
			{
				ThumbnailTools::RenderThumbnail(
					Obj,
					256,
					256,
					ThumbnailTools::EThumbnailTextureFlushMode::NeverFlush,
					nullptr,
					&Thumbnail);
				bHasThumb = Thumbnail.GetImageWidth() > 0 && Thumbnail.GetImageHeight() > 0;
			}
		}
	}

	if (!bHasThumb)
	{
		OutError = FString::Printf(TEXT("No thumbnail available for %s"), *Res.CanonicalPackagePath);
		return false;
	}

	const TArray<uint8>& Uncompressed = Thumbnail.GetUncompressedImageData();
	const int32 Width = Thumbnail.GetImageWidth();
	const int32 Height = Thumbnail.GetImageHeight();
	if (Uncompressed.Num() < Width * Height * 4)
	{
		OutError = TEXT("Thumbnail pixel buffer is empty.");
		return false;
	}

	// Copy pixels and ensure opaque alpha if thumbnail renderer produced zero alpha
	TArray<uint8> Pixels = Uncompressed;
	bool bAllZeroAlpha = true;
	for (int32 i = 3; i < Pixels.Num(); i += 4)
	{
		if (Pixels[i] != 0)
		{
			bAllZeroAlpha = false;
			break;
		}
	}
	if (bAllZeroAlpha)
	{
		for (int32 i = 3; i < Pixels.Num(); i += 4)
		{
			Pixels[i] = 255;
		}
	}

	if (!CompressBGRA8ToPng(Pixels.GetData(), Width, Height, OutPngBytes))
	{
		OutError = TEXT("Failed to PNG-encode asset thumbnail.");
		return false;
	}
	return true;
}

FString FHexNoteIntrospector::CaptureViewportJson()
{
	check(IsInGameThread());

	if (!GEditor)
	{
		return MakeErrorJson(TEXT("GEditor is unavailable."));
	}

	FLevelEditorViewportClient* ViewportClient = nullptr;
	if (GCurrentLevelEditingViewportClient && GCurrentLevelEditingViewportClient->Viewport)
	{
		ViewportClient = GCurrentLevelEditingViewportClient;
	}
	if (!ViewportClient)
	{
		for (FLevelEditorViewportClient* Client : GEditor->GetLevelViewportClients())
		{
			if (Client && Client->IsPerspective() && Client->Viewport)
			{
				ViewportClient = Client;
				break;
			}
		}
	}

	if (!ViewportClient || !ViewportClient->Viewport)
	{
		return MakeErrorJson(TEXT("No active Level Editor viewport is available for capture."));
	}

	FViewport* Viewport = ViewportClient->Viewport;
	const FIntPoint Size = Viewport->GetSizeXY();
	if (Size.X <= 0 || Size.Y <= 0)
	{
		return MakeErrorJson(TEXT("Active viewport has zero dimensions."));
	}

	TArray<FColor> Pixels;
	if (!Viewport->ReadPixels(Pixels) || Pixels.Num() != Size.X * Size.Y)
	{
		return MakeErrorJson(TEXT("Failed to read pixels from active Level Editor viewport."));
	}

	for (FColor& Pixel : Pixels)
	{
		Pixel.A = 255;
	}

	TArray<uint8> PngBytes;
	if (!CompressBGRA8ToPng(Pixels.GetData(), Size.X, Size.Y, PngBytes))
	{
		return MakeErrorJson(TEXT("Failed to encode viewport capture as PNG."));
	}

	UWorld* World = ViewportClient->GetWorld();
	if (!World)
	{
		World = GEditor->GetEditorWorldContext().World();
	}
	const FString MapPath = World ? World->GetOutermost()->GetName() : TEXT("/Game/Untitled");
	const FString CameraUri = FHexNoteLinkResolver::BuildCameraUri(
		MapPath,
		ViewportClient->GetViewLocation(),
		ViewportClient->GetViewRotation());

	const FDateTime Now = FDateTime::Now();
	const FString Filename = FString::Printf(
		TEXT("viewport_%04d%02d%02d_%02d%02d%02d.png"),
		Now.GetYear(), Now.GetMonth(), Now.GetDay(),
		Now.GetHour(), Now.GetMinute(), Now.GetSecond());

	TSharedRef<FJsonObject> Root = MakeShared<FJsonObject>();
	Root->SetBoolField(TEXT("ok"), true);
	Root->SetStringField(TEXT("imageBase64"), FBase64::Encode(PngBytes));
	Root->SetStringField(TEXT("cameraUri"), CameraUri);
	Root->SetStringField(TEXT("mapPath"), MapPath);
	Root->SetNumberField(TEXT("width"), Size.X);
	Root->SetNumberField(TEXT("height"), Size.Y);
	Root->SetStringField(TEXT("filename"), Filename);
	return SerializeJsonObject(Root);
}
