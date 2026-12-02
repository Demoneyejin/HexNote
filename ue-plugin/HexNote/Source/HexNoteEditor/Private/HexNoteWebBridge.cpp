// Copyright HexNote. All Rights Reserved.

#include "HexNoteWebBridge.h"

#include "DesktopPlatformModule.h"
#include "Dom/JsonObject.h"
#include "Dom/JsonValue.h"
#include "Framework/Application/SlateApplication.h"
#include "HAL/PlatformProcess.h"
#include "IDesktopPlatform.h"
#include "Misc/Paths.h"
#include "Serialization/JsonReader.h"
#include "Serialization/JsonSerializer.h"
#include "Serialization/JsonWriter.h"

#include "HexNoteEditorModule.h"
#include "HexNoteHttpServer.h"
#include "HexNoteIntrospector.h"
#include "HexNoteLinkResolver.h"

namespace
{
	FString SerializeBridgeJson(const TSharedRef<FJsonObject>& Obj)
	{
		FString Out;
		TSharedRef<TJsonWriter<TCHAR, TCondensedJsonPrintPolicy<TCHAR>>> Writer =
			TJsonWriterFactory<TCHAR, TCondensedJsonPrintPolicy<TCHAR>>::Create(&Out);
		FJsonSerializer::Serialize(Obj, Writer);
		return Out;
	}
}

FString UHexNoteWebBridge::NavigateUri(const FString& Uri)
{
	if (!FHexNoteEditorModule::IsAvailable())
	{
		return FHexNoteIntrospector::MakeErrorJson(TEXT("HexNoteEditor module is not loaded."));
	}
	return FHexNoteIntrospector::BuildNavigateJson(FHexNoteEditorModule::Get().GetLinkResolver(), Uri);
}

FString UHexNoteWebBridge::GetStatus()
{
	const int32 Port = FHexNoteEditorModule::IsAvailable() ? FHexNoteEditorModule::Get().GetHttpServer().GetPort() : 0;
	return FHexNoteIntrospector::BuildStatusJson(Port);
}

FString UHexNoteWebBridge::SearchAssets(const FString& Query, const FString& ClassFilter, int32 Limit)
{
	return FHexNoteIntrospector::SearchAssetsJson(Query, ClassFilter, Limit);
}

FString UHexNoteWebBridge::SearchActors(const FString& Query, const FString& LevelFilter, int32 Limit)
{
	return FHexNoteIntrospector::SearchActorsJson(Query, LevelFilter, Limit);
}

FString UHexNoteWebBridge::SearchCpp(const FString& Query, const FString& Symbol, int32 Limit)
{
	return FHexNoteIntrospector::SearchCppJson(Query, Symbol, Limit);
}

FString UHexNoteWebBridge::InspectBlueprint(const FString& AssetPath)
{
	return FHexNoteIntrospector::InspectBlueprintJson(AssetPath);
}

FString UHexNoteWebBridge::ValidateLinks(const FString& UrisJson)
{
	TArray<FString> Uris;
	const FString Trimmed = UrisJson.TrimStartAndEnd();
	if (Trimmed.StartsWith(TEXT("[")))
	{
		TArray<TSharedPtr<FJsonValue>> Arr;
		TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(Trimmed);
		if (FJsonSerializer::Deserialize(Reader, Arr))
		{
			for (const TSharedPtr<FJsonValue>& Val : Arr)
			{
				FString S;
				if (Val.IsValid() && Val->TryGetString(S))
				{
					Uris.Add(S);
				}
			}
		}
	}
	else if (Trimmed.StartsWith(TEXT("{")))
	{
		TSharedPtr<FJsonObject> Root;
		TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(Trimmed);
		if (FJsonSerializer::Deserialize(Reader, Root) && Root.IsValid())
		{
			const TArray<TSharedPtr<FJsonValue>>* Arr = nullptr;
			if (Root->TryGetArrayField(TEXT("uris"), Arr) && Arr)
			{
				for (const TSharedPtr<FJsonValue>& Val : *Arr)
				{
					FString S;
					if (Val.IsValid() && Val->TryGetString(S))
					{
						Uris.Add(S);
					}
				}
			}
		}
	}

	return FHexNoteIntrospector::ValidateLinksJson(Uris);
}

FString UHexNoteWebBridge::CaptureViewport()
{
	return FHexNoteIntrospector::CaptureViewportJson();
}

FString UHexNoteWebBridge::OpenExternalUrl(const FString& Url)
{
	const FString CleanUrl = Url.TrimStartAndEnd();
	if (!CleanUrl.StartsWith(TEXT("http://"), ESearchCase::IgnoreCase)
		&& !CleanUrl.StartsWith(TEXT("https://"), ESearchCase::IgnoreCase))
	{
		return FHexNoteIntrospector::MakeErrorJson(TEXT("Only http:// and https:// URLs are permitted."));
	}

	FPlatformProcess::LaunchURL(*CleanUrl, nullptr, nullptr);

	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	Obj->SetBoolField(TEXT("ok"), true);
	return SerializeBridgeJson(Obj);
}

FString UHexNoteWebBridge::PickExportDirectory()
{
	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();

	IDesktopPlatform* DesktopPlatform = FDesktopPlatformModule::Get();
	if (!DesktopPlatform)
	{
		Obj->SetBoolField(TEXT("ok"), false);
		Obj->SetStringField(TEXT("path"), TEXT(""));
		Obj->SetStringField(TEXT("error"), TEXT("DesktopPlatform module is unavailable."));
		return SerializeBridgeJson(Obj);
	}

	const void* ParentWindowHandle = FSlateApplication::IsInitialized()
		? FSlateApplication::Get().FindBestParentWindowHandleForDialogs(nullptr)
		: nullptr;

	FString ChosenDir;
	const FString DefaultPath = FPaths::ConvertRelativePathToFull(FPaths::ProjectDir());
	const bool bPicked = DesktopPlatform->OpenDirectoryDialog(
		ParentWindowHandle,
		TEXT("Choose HexNote Export Directory"),
		DefaultPath,
		ChosenDir);

	if (bPicked && !ChosenDir.IsEmpty())
	{
		Obj->SetBoolField(TEXT("ok"), true);
		Obj->SetStringField(TEXT("path"), ChosenDir);
	}
	else
	{
		Obj->SetBoolField(TEXT("ok"), false);
		Obj->SetBoolField(TEXT("cancelled"), true);
		Obj->SetStringField(TEXT("path"), TEXT(""));
	}

	return SerializeBridgeJson(Obj);
}
