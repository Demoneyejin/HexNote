// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "UObject/Object.h"
#include "HexNoteWebBridge.generated.h"

/**
 * Bound to SWebBrowser via BindUObject("hexnote", Bridge, true).
 * Unreal automatically exposes all UFUNCTIONs as lowercase Promise-returning methods
 * on `window.ue.hexnote.*`:
 *   navigateuri, getstatus, searchassets, searchactors, searchcpp,
 *   inspectblueprint, validatelinks, captureviewport, openexternalurl, pickexportdirectory.
 */
UCLASS()
class HEXNOTEEDITOR_API UHexNoteWebBridge : public UObject
{
	GENERATED_BODY()

public:
	UFUNCTION()
	FString NavigateUri(const FString& Uri);

	UFUNCTION()
	FString GetStatus();

	UFUNCTION()
	FString SearchAssets(const FString& Query, const FString& ClassFilter, int32 Limit);

	UFUNCTION()
	FString SearchActors(const FString& Query, const FString& LevelFilter, int32 Limit);

	UFUNCTION()
	FString SearchCpp(const FString& Query, const FString& Symbol, int32 Limit);

	UFUNCTION()
	FString InspectBlueprint(const FString& AssetPath);

	UFUNCTION()
	FString ValidateLinks(const FString& UrisJson);

	UFUNCTION()
	FString CaptureViewport();

	UFUNCTION()
	FString OpenExternalUrl(const FString& Url);

	UFUNCTION()
	FString PickExportDirectory();
};
