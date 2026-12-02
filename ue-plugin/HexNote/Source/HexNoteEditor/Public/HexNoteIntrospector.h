// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"

class FHexNoteLinkResolver;

/**
 * GameThread Unreal Engine editor introspection, search, link validation,
 * thumbnail extraction, and active viewport screenshot capture.
 * Used identically by both FHexNoteHttpServer (/ue/*) and UHexNoteWebBridge (window.ue.hexnote.*).
 */
class HEXNOTEEDITOR_API FHexNoteIntrospector
{
public:
	/** GET /ue/status & getstatus() */
	static FString BuildStatusJson(int32 HttpPort);

	/** POST /ue/navigate & navigateuri() */
	static FString BuildNavigateJson(FHexNoteLinkResolver& Resolver, const FString& Uri);

	/** GET /ue/search/assets?q=&class=&limit=25 & searchassets() */
	static FString SearchAssetsJson(const FString& Query, const FString& ClassFilter, int32 Limit);

	/** GET /ue/search/actors?q=&level=&limit=25 & searchactors() */
	static FString SearchActorsJson(const FString& Query, const FString& LevelFilter, int32 Limit);

	/** GET /ue/inspect/blueprint?path= & inspectblueprint() */
	static FString InspectBlueprintJson(const FString& AssetPath);

	/** GET /ue/search/cpp?q=&symbol=&limit=25 & searchcpp() */
	static FString SearchCppJson(const FString& Query, const FString& Symbol, int32 Limit);

	/** POST /ue/validate-links & validatelinks() */
	static FString ValidateLinksJson(const TArray<FString>& Uris);

	/** GET /ue/thumbnail?path= -> PNG bytes */
	static bool GetAssetThumbnailPng(const FString& AssetPath, TArray<uint8>& OutPngBytes, FString& OutError);

	/** POST /ue/capture-viewport & captureviewport() */
	static FString CaptureViewportJson();

	/** Helper to serialize a simple {"ok":bool,"error":"..."} response */
	static FString MakeErrorJson(const FString& ErrorMessage);
};
