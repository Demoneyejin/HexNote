// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "Containers/Ticker.h"
#include "HAL/PlatformProcess.h"
#include "Templates/Atomic.h"

struct FHexNoteServerInfo
{
	int32 Port = 0;
	FString Token;
	int32 Pid = 0;

	bool IsValid() const { return Port > 0 && !Token.IsEmpty(); }
};

struct FHexNoteBacklink
{
	FString DocumentId;
	FString Title;
	FString DriveFileId;
	FString RefType;
	FString RawUri;
};

/**
 * Manages discovery and lifecycle of the local HexNote headless daemon,
 * writes/cleans up %APPDATA%/HexNote/ue_instances/<projectHash>.json,
 * and sends authenticated HTTP requests to HexNote's /api/ue/* endpoints.
 */
class HEXNOTEEDITOR_API FHexNoteDaemonManager
{
public:
	FHexNoteDaemonManager();
	~FHexNoteDaemonManager();

	/** Returns %APPDATA%/HexNote (or platform user config equivalent). */
	static FString GetHexNoteDataDir();

	/** Reads %APPDATA%/HexNote/server.json if present. */
	static bool ReadServerJson(FHexNoteServerInfo& OutInfo);

	/** Writes %APPDATA%/HexNote/ue_instances/<projectHash>.json for this UE editor session. */
	bool RegisterUEInstance(int32 InHttpPort, const FString& InHttpToken);

	/** Re-writes the instance JSON (e.g. when WorkspaceDriveFolderId changes in Project Settings). */
	bool RefreshUEInstanceRegistration();

	/** Deletes %APPDATA%/HexNote/ue_instances/<projectHash>.json. */
	void UnregisterUEInstance();

	/** Checks daemon health; spawns `hexnote.exe --headless` if AutoStartDaemon is enabled and polls until ready. */
	void EnsureDaemonRunning(TFunction<void(bool bReady, FString StatusMessage)> OnComplete);

	/** Probes current daemon /api/health without spawning a new process. */
	void ProbeHealth(TFunction<void(bool bHealthy, FHexNoteServerInfo Info)> OnComplete);

	/** Returns the last known daemon server info (attempts fresh read of server.json if unset). */
	FHexNoteServerInfo GetServerInfo();

	/** Builds the embedded UE browser URL: http://127.0.0.1:<port>/?embed=ue&token=<tok>&driveFolderId=<id>. */
	FString BuildEmbeddedBrowserUrl() const;

	/** Async GET /api/ue/backlinks?target=&guid= */
	void QueryBacklinks(const FString& TargetPath, const FString& TargetGuid, TFunction<void(bool bOk, TArray<FHexNoteBacklink> Backlinks)> OnComplete);

	/** Async POST /api/ue/open-doc */
	void OpenDoc(const FString& DocId, const FString& DriveFileId, const FString& RelPath, TFunction<void(bool bOk, FString Error)> OnComplete);

	/** Async POST /api/ue/insert-ref */
	void InsertRef(const FString& Uri, const FString& Label, const FString& Markdown, const FString& RefType, TFunction<void(bool bOk, FString Error)> OnComplete);

	/** Async POST /api/ue/create-doc-for-ref */
	void CreateDocForRef(const FString& Title, const FString& ParentPath, const FString& Content, TFunction<void(bool bOk, FString DocId, FString Error)> OnComplete);

	/** Async POST /api/ue/rewrite-ref */
	void RewriteRef(const FString& OldPath, const FString& NewPath, TFunction<void(bool bOk, TArray<FString> UpdatedDocIds, FString Error)> OnComplete);

	/** Cleans up timers, proc handle, and ue_instances registration. */
	void Shutdown();

private:
	void StartPollingDaemon(TFunction<void(bool bReady, FString StatusMessage)> OnComplete);
	void StopPolling();
	void CloseSpawnedProcHandle();
	bool EnsureValidServerInfo(FHexNoteServerInfo& OutInfo);
	void SendAuthorizedJsonRequest(
		const FString& Verb,
		const FString& EndpointPathAndQuery,
		const FString& JsonBody,
		TFunction<void(bool bSuccess, int32 ResponseCode, FString ResponseBody)> OnComplete);

	TSharedPtr<TAtomic<bool>> bIsAlive;
	FHexNoteServerInfo CachedServerInfo;

	int32 RegisteredHttpPort = 0;
	FString RegisteredHttpToken;
	FString RegisteredInstanceFilePath;

	FProcHandle SpawnedDaemonHandle;
	FTSTicker::FDelegateHandle PollTickerHandle;
	int32 PollAttemptsRemaining = 0;
	bool bPollRequestInFlight = false;
	TArray<TFunction<void(bool, FString)>> PendingReadyCallbacks;
};
