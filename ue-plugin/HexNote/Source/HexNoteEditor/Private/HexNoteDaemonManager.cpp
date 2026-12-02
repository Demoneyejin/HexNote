// Copyright HexNote. All Rights Reserved.

#include "HexNoteDaemonManager.h"

#include "Dom/JsonObject.h"
#include "GenericPlatform/GenericPlatformHttp.h"
#include "HAL/FileManager.h"
#include "HAL/PlatformMisc.h"
#include "HttpModule.h"
#include "Interfaces/IHttpRequest.h"
#include "Interfaces/IHttpResponse.h"
#include "Misc/App.h"
#include "Misc/EngineVersion.h"
#include "Misc/FileHelper.h"
#include "Misc/Paths.h"
#include "Misc/SecureHash.h"
#include "Serialization/JsonReader.h"
#include "Serialization/JsonSerializer.h"
#include "Serialization/JsonWriter.h"

#include "HexNoteSettings.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteDaemon, Log, All);

FHexNoteDaemonManager::FHexNoteDaemonManager()
	: bIsAlive(MakeShared<TAtomic<bool>>(true))
{
}

FHexNoteDaemonManager::~FHexNoteDaemonManager()
{
	Shutdown();
}

FString FHexNoteDaemonManager::GetHexNoteDataDir()
{
	FString BaseDir = FPlatformMisc::GetEnvironmentVariable(TEXT("APPDATA"));
	if (BaseDir.IsEmpty())
	{
		BaseDir = FPlatformProcess::UserSettingsDir();
	}
	FString DataDir = FPaths::Combine(BaseDir, TEXT("HexNote"));
	FPaths::NormalizeDirectoryName(DataDir);
	return DataDir;
}

bool FHexNoteDaemonManager::ReadServerJson(FHexNoteServerInfo& OutInfo)
{
	OutInfo = FHexNoteServerInfo();

	const FString ServerJsonPath = FPaths::Combine(GetHexNoteDataDir(), TEXT("server.json"));
	FString JsonStr;
	if (!FFileHelper::LoadFileToString(JsonStr, *ServerJsonPath))
	{
		return false;
	}

	TSharedPtr<FJsonObject> Root;
	TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(JsonStr);
	if (!FJsonSerializer::Deserialize(Reader, Root) || !Root.IsValid())
	{
		return false;
	}

	int32 Port = 0;
	int32 Pid = 0;
	FString Token;
	Root->TryGetNumberField(TEXT("port"), Port);
	Root->TryGetNumberField(TEXT("pid"), Pid);
	Root->TryGetStringField(TEXT("token"), Token);

	if (Port <= 0 || Port > 65535 || Token.IsEmpty())
	{
		return false;
	}

	OutInfo.Port = Port;
	OutInfo.Token = Token;
	OutInfo.Pid = Pid;
	return true;
}

bool FHexNoteDaemonManager::RegisterUEInstance(int32 InHttpPort, const FString& InHttpToken)
{
	RegisteredHttpPort = InHttpPort;
	RegisteredHttpToken = InHttpToken;
	return RefreshUEInstanceRegistration();
}

bool FHexNoteDaemonManager::RefreshUEInstanceRegistration()
{
	if (RegisteredHttpPort <= 0 || RegisteredHttpToken.IsEmpty())
	{
		return false;
	}

	FString UProjectPath = FPaths::GetProjectFilePath();
	if (!UProjectPath.IsEmpty())
	{
		UProjectPath = FPaths::ConvertRelativePathToFull(UProjectPath);
		FPaths::NormalizeFilename(UProjectPath);
	}
	else
	{
		UProjectPath = FPaths::ConvertRelativePathToFull(FPaths::ProjectDir());
		FPaths::NormalizeDirectoryName(UProjectPath);
	}

	const FString ProjectName = FApp::GetProjectName();
	const FString HashInput = UProjectPath.ToLower();
	const FString FullMd5 = FMD5::HashAnsiString(*HashInput);
	const FString ProjectHash = FullMd5.Left(16);

	const FString InstancesDir = FPaths::Combine(GetHexNoteDataDir(), TEXT("ue_instances"));
	IFileManager::Get().MakeDirectory(*InstancesDir, /*Tree=*/true);

	RegisteredInstanceFilePath = FPaths::Combine(InstancesDir, ProjectHash + TEXT(".json"));

	const UHexNoteSettings* Settings = UHexNoteSettings::Get();
	const FString WorkspaceDriveFolderId = Settings ? Settings->WorkspaceDriveFolderId : FString();

	const FEngineVersion& EngineVer = FEngineVersion::Current();
	const FString EngineVersionStr = FString::Printf(TEXT("%d.%d.%d"), EngineVer.GetMajor(), EngineVer.GetMinor(), EngineVer.GetPatch());

	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	Obj->SetStringField(TEXT("projectName"), ProjectName);
	Obj->SetStringField(TEXT("uprojectPath"), UProjectPath);
	Obj->SetNumberField(TEXT("port"), RegisteredHttpPort);
	Obj->SetStringField(TEXT("token"), RegisteredHttpToken);
	Obj->SetNumberField(TEXT("pid"), static_cast<double>(FPlatformProcess::GetCurrentProcessId()));
	Obj->SetStringField(TEXT("engineVersion"), EngineVersionStr);
	Obj->SetStringField(TEXT("workspaceDriveFolderId"), WorkspaceDriveFolderId);

	FString OutputJson;
	TSharedRef<TJsonWriter<>> Writer = TJsonWriterFactory<>::Create(&OutputJson);
	if (!FJsonSerializer::Serialize(Obj, Writer))
	{
		return false;
	}

	if (!FFileHelper::SaveStringToFile(OutputJson, *RegisteredInstanceFilePath, FFileHelper::EEncodingOptions::ForceUTF8WithoutBOM))
	{
		UE_LOG(LogHexNoteDaemon, Warning, TEXT("Failed to write UE instance file: %s"), *RegisteredInstanceFilePath);
		return false;
	}

	UE_LOG(LogHexNoteDaemon, Log, TEXT("Registered HexNote UE instance at %s (127.0.0.1:%d)"), *RegisteredInstanceFilePath, RegisteredHttpPort);
	return true;
}

void FHexNoteDaemonManager::UnregisterUEInstance()
{
	if (!RegisteredInstanceFilePath.IsEmpty())
	{
		if (IFileManager::Get().FileExists(*RegisteredInstanceFilePath))
		{
			IFileManager::Get().Delete(*RegisteredInstanceFilePath, /*RequireExists=*/false, /*EvenReadOnly=*/true, /*Quiet=*/true);
			UE_LOG(LogHexNoteDaemon, Log, TEXT("Cleaned up HexNote UE instance file: %s"), *RegisteredInstanceFilePath);
		}
		RegisteredInstanceFilePath.Empty();
	}
}

void FHexNoteDaemonManager::ProbeHealth(TFunction<void(bool bHealthy, FHexNoteServerInfo Info)> OnComplete)
{
	FHexNoteServerInfo Info;
	if (!ReadServerJson(Info))
	{
		if (OnComplete)
		{
			OnComplete(false, FHexNoteServerInfo());
		}
		return;
	}

	TSharedRef<IHttpRequest, ESPMode::ThreadSafe> Request = FHttpModule::Get().CreateRequest();
	Request->SetURL(FString::Printf(TEXT("http://127.0.0.1:%d/api/health"), Info.Port));
	Request->SetVerb(TEXT("GET"));
	Request->SetTimeout(2.0f);

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	Request->OnProcessRequestComplete().BindLambda(
		[this, AliveGuard, Info, OnComplete = MoveTemp(OnComplete)](FHttpRequestPtr /*Req*/, FHttpResponsePtr Resp, bool bConnected) mutable
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return;
			}

			const bool bHealthy = bConnected && Resp.IsValid() && Resp->GetResponseCode() == 200;
			if (bHealthy)
			{
				CachedServerInfo = Info;
			}
			if (OnComplete)
			{
				OnComplete(bHealthy, bHealthy ? Info : FHexNoteServerInfo());
			}
		});

	Request->ProcessRequest();
}

void FHexNoteDaemonManager::EnsureDaemonRunning(TFunction<void(bool bReady, FString StatusMessage)> OnComplete)
{
	ProbeHealth([this, OnComplete = MoveTemp(OnComplete)](bool bHealthy, FHexNoteServerInfo Info) mutable
	{
		if (!bIsAlive.IsValid() || !bIsAlive->Load())
		{
			return;
		}

		if (bHealthy && Info.IsValid())
		{
			CachedServerInfo = Info;
			if (OnComplete)
			{
				OnComplete(true, TEXT("Connected to HexNote daemon."));
			}
			return;
		}

		const UHexNoteSettings* Settings = UHexNoteSettings::Get();
		if (!Settings || !Settings->AutoStartDaemon)
		{
			if (OnComplete)
			{
				OnComplete(false, TEXT("HexNote daemon is not running and Auto-Start Daemon is disabled in Project Settings -> Plugins -> HexNote."));
			}
			return;
		}

		// If already polling a spawned daemon, queue callback.
		if (PollTickerHandle.IsValid())
		{
			if (OnComplete)
			{
				PendingReadyCallbacks.Add(MoveTemp(OnComplete));
			}
			return;
		}

		const FString ExePath = Settings->ResolveHexNoteExecutablePath();
		if (ExePath.IsEmpty() || !FPaths::FileExists(ExePath))
		{
			const FString Msg = TEXT("HexNote executable (hexnote.exe) was not found. Configure HexNote Executable Path in Project Settings -> Plugins -> HexNote.");
			UE_LOG(LogHexNoteDaemon, Warning, TEXT("%s"), *Msg);
			if (OnComplete)
			{
				OnComplete(false, Msg);
			}
			return;
		}

		CloseSpawnedProcHandle();

		uint32 SpawnedPid = 0;
		const FString WorkDir = FPaths::GetPath(ExePath);
		SpawnedDaemonHandle = FPlatformProcess::CreateProc(
			*ExePath,
			TEXT("--headless"),
			/*bLaunchDetached=*/true,
			/*bLaunchHidden=*/true,
			/*bLaunchReallyHidden=*/true,
			&SpawnedPid,
			/*PriorityModifier=*/0,
			WorkDir.IsEmpty() ? nullptr : *WorkDir,
			/*PipeWriteChild=*/nullptr,
			/*PipeReadChild=*/nullptr);

		if (!SpawnedDaemonHandle.IsValid())
		{
			const FString Msg = FString::Printf(TEXT("Failed to launch HexNote daemon at: %s"), *ExePath);
			UE_LOG(LogHexNoteDaemon, Error, TEXT("%s"), *Msg);
			if (OnComplete)
			{
				OnComplete(false, Msg);
			}
			return;
		}

		UE_LOG(LogHexNoteDaemon, Log, TEXT("Spawned HexNote headless daemon (PID %u): %s"), SpawnedPid, *ExePath);
		StartPollingDaemon(MoveTemp(OnComplete));
	});
}

void FHexNoteDaemonManager::StartPollingDaemon(TFunction<void(bool bReady, FString StatusMessage)> OnComplete)
{
	if (OnComplete)
	{
		PendingReadyCallbacks.Add(MoveTemp(OnComplete));
	}

	PollAttemptsRemaining = 24; // ~8.4s at 0.35s interval
	bPollRequestInFlight = false;

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	PollTickerHandle = FTSTicker::GetCoreTicker().AddTicker(
		FTickerDelegate::CreateLambda([this, AliveGuard](float /*DeltaTime*/) -> bool
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return false;
			}

			if (bPollRequestInFlight)
			{
				return true;
			}

			if (PollAttemptsRemaining <= 0)
			{
				TArray<TFunction<void(bool, FString)>> Callbacks = MoveTemp(PendingReadyCallbacks);
				StopPolling();
				for (auto& Cb : Callbacks)
				{
					if (Cb)
					{
						Cb(false, TEXT("Timed out waiting for HexNote daemon to become healthy on 127.0.0.1."));
					}
				}
				return false;
			}

			--PollAttemptsRemaining;
			bPollRequestInFlight = true;

			ProbeHealth([this, AliveGuard](bool bHealthy, FHexNoteServerInfo Info)
			{
				if (!AliveGuard.IsValid() || !AliveGuard->Load())
				{
					return;
				}
				bPollRequestInFlight = false;

				if (bHealthy && Info.IsValid())
				{
					CachedServerInfo = Info;
					TArray<TFunction<void(bool, FString)>> Callbacks = MoveTemp(PendingReadyCallbacks);
					StopPolling();
					for (auto& Cb : Callbacks)
					{
						if (Cb)
						{
							Cb(true, TEXT("HexNote daemon started and connected."));
						}
					}
				}
			});

			return true;
		}),
		0.35f);
}

void FHexNoteDaemonManager::StopPolling()
{
	if (PollTickerHandle.IsValid())
	{
		FTSTicker::GetCoreTicker().RemoveTicker(PollTickerHandle);
		PollTickerHandle.Reset();
	}
	bPollRequestInFlight = false;
	PollAttemptsRemaining = 0;
}

void FHexNoteDaemonManager::CloseSpawnedProcHandle()
{
	if (SpawnedDaemonHandle.IsValid())
	{
		FPlatformProcess::CloseProc(SpawnedDaemonHandle);
		SpawnedDaemonHandle.Reset();
	}
}

FHexNoteServerInfo FHexNoteDaemonManager::GetServerInfo()
{
	if (!CachedServerInfo.IsValid())
	{
		ReadServerJson(CachedServerInfo);
	}
	return CachedServerInfo;
}

bool FHexNoteDaemonManager::EnsureValidServerInfo(FHexNoteServerInfo& OutInfo)
{
	// Always prefer a fresh server.json read if available so daemon restarts are picked up seamlessly.
	FHexNoteServerInfo FreshInfo;
	if (ReadServerJson(FreshInfo))
	{
		CachedServerInfo = FreshInfo;
		OutInfo = FreshInfo;
		return true;
	}
	if (CachedServerInfo.IsValid())
	{
		OutInfo = CachedServerInfo;
		return true;
	}
	return false;
}

FString FHexNoteDaemonManager::BuildEmbeddedBrowserUrl() const
{
	FHexNoteServerInfo Info = CachedServerInfo;
	if (!Info.IsValid())
	{
		ReadServerJson(Info);
	}
	if (!Info.IsValid())
	{
		return FString();
	}

	const UHexNoteSettings* Settings = UHexNoteSettings::Get();
	const FString FolderId = Settings ? Settings->WorkspaceDriveFolderId.TrimStartAndEnd() : FString();

	FString Url = FString::Printf(
		TEXT("http://127.0.0.1:%d/?embed=ue&token=%s"),
		Info.Port,
		*FGenericPlatformHttp::UrlEncode(Info.Token));

	if (!FolderId.IsEmpty())
	{
		Url += FString::Printf(TEXT("&driveFolderId=%s"), *FGenericPlatformHttp::UrlEncode(FolderId));
	}

	return Url;
}

void FHexNoteDaemonManager::SendAuthorizedJsonRequest(
	const FString& Verb,
	const FString& EndpointPathAndQuery,
	const FString& JsonBody,
	TFunction<void(bool bSuccess, int32 ResponseCode, FString ResponseBody)> OnComplete)
{
	FHexNoteServerInfo Info;
	if (!EnsureValidServerInfo(Info))
	{
		if (OnComplete)
		{
			OnComplete(false, 0, TEXT("HexNote daemon is not running."));
		}
		return;
	}

	TSharedRef<IHttpRequest, ESPMode::ThreadSafe> Request = FHttpModule::Get().CreateRequest();
	Request->SetURL(FString::Printf(TEXT("http://127.0.0.1:%d%s"), Info.Port, *EndpointPathAndQuery));
	Request->SetVerb(Verb);
	Request->SetHeader(TEXT("Authorization"), FString::Printf(TEXT("Bearer %s"), *Info.Token));
	Request->SetHeader(TEXT("Origin"), FString::Printf(TEXT("http://127.0.0.1:%d"), Info.Port));
	Request->SetTimeout(8.0f);

	if (!JsonBody.IsEmpty())
	{
		Request->SetHeader(TEXT("Content-Type"), TEXT("application/json"));
		Request->SetContentAsString(JsonBody);
	}

	TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;
	Request->OnProcessRequestComplete().BindLambda(
		[AliveGuard, OnComplete = MoveTemp(OnComplete)](FHttpRequestPtr /*Req*/, FHttpResponsePtr Resp, bool bConnected) mutable
		{
			if (!AliveGuard.IsValid() || !AliveGuard->Load())
			{
				return;
			}
			if (!bConnected || !Resp.IsValid())
			{
				if (OnComplete)
				{
					OnComplete(false, 0, TEXT("Failed to reach HexNote daemon."));
				}
				return;
			}
			const int32 Code = Resp->GetResponseCode();
			const bool bOk = (Code >= 200 && Code < 300);
			if (OnComplete)
			{
				OnComplete(bOk, Code, Resp->GetContentAsString());
			}
		});

	Request->ProcessRequest();
}

void FHexNoteDaemonManager::QueryBacklinks(
	const FString& TargetPath,
	const FString& TargetGuid,
	TFunction<void(bool bOk, TArray<FHexNoteBacklink> Backlinks)> OnComplete)
{
	FString Query = FString::Printf(TEXT("/api/ue/backlinks?target=%s"), *FGenericPlatformHttp::UrlEncode(TargetPath));
	if (!TargetGuid.IsEmpty())
	{
		Query += FString::Printf(TEXT("&guid=%s"), *FGenericPlatformHttp::UrlEncode(TargetGuid));
	}

	SendAuthorizedJsonRequest(TEXT("GET"), Query, FString(),
		[OnComplete = MoveTemp(OnComplete)](bool bOk, int32 /*Code*/, FString Body) mutable
		{
			TArray<FHexNoteBacklink> Results;
			if (bOk)
			{
				TSharedPtr<FJsonObject> Root;
				TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(Body);
				if (FJsonSerializer::Deserialize(Reader, Root) && Root.IsValid())
				{
					const TArray<TSharedPtr<FJsonValue>>* Arr = nullptr;
					if (Root->TryGetArrayField(TEXT("backlinks"), Arr) && Arr)
					{
						for (const TSharedPtr<FJsonValue>& Val : *Arr)
						{
							const TSharedPtr<FJsonObject>* Item = nullptr;
							if (Val.IsValid() && Val->TryGetObject(Item) && Item && Item->IsValid())
							{
								FHexNoteBacklink Entry;
								if (!(*Item)->TryGetStringField(TEXT("documentId"), Entry.DocumentId))
								{
									(*Item)->TryGetStringField(TEXT("DocumentID"), Entry.DocumentId);
								}
								if (!(*Item)->TryGetStringField(TEXT("title"), Entry.Title))
								{
									(*Item)->TryGetStringField(TEXT("Title"), Entry.Title);
								}
								if (!(*Item)->TryGetStringField(TEXT("driveFileId"), Entry.DriveFileId))
								{
									(*Item)->TryGetStringField(TEXT("DriveFileID"), Entry.DriveFileId);
								}
								if (!(*Item)->TryGetStringField(TEXT("refType"), Entry.RefType))
								{
									(*Item)->TryGetStringField(TEXT("RefType"), Entry.RefType);
								}
								if (!(*Item)->TryGetStringField(TEXT("rawUri"), Entry.RawUri))
								{
									(*Item)->TryGetStringField(TEXT("RawURI"), Entry.RawUri);
								}
								Results.Add(MoveTemp(Entry));
							}
						}
					}
				}
			}
			if (OnComplete)
			{
				OnComplete(bOk, MoveTemp(Results));
			}
		});
}

void FHexNoteDaemonManager::OpenDoc(
	const FString& DocId,
	const FString& DriveFileId,
	const FString& RelPath,
	TFunction<void(bool bOk, FString Error)> OnComplete)
{
	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	if (!DocId.IsEmpty())
	{
		Obj->SetStringField(TEXT("docId"), DocId);
	}
	if (!DriveFileId.IsEmpty())
	{
		Obj->SetStringField(TEXT("driveFileId"), DriveFileId);
	}
	if (!RelPath.IsEmpty())
	{
		Obj->SetStringField(TEXT("path"), RelPath);
	}

	FString Body;
	TSharedRef<TJsonWriter<>> Writer = TJsonWriterFactory<>::Create(&Body);
	FJsonSerializer::Serialize(Obj, Writer);

	SendAuthorizedJsonRequest(TEXT("POST"), TEXT("/api/ue/open-doc"), Body,
		[OnComplete = MoveTemp(OnComplete)](bool bOk, int32 /*Code*/, FString RespBody) mutable
		{
			if (OnComplete)
			{
				OnComplete(bOk, bOk ? FString() : RespBody);
			}
		});
}

void FHexNoteDaemonManager::InsertRef(
	const FString& Uri,
	const FString& Label,
	const FString& Markdown,
	const FString& RefType,
	TFunction<void(bool bOk, FString Error)> OnComplete)
{
	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	Obj->SetStringField(TEXT("uri"), Uri);
	Obj->SetStringField(TEXT("label"), Label);
	Obj->SetStringField(TEXT("markdown"), Markdown);
	Obj->SetStringField(TEXT("refType"), RefType);

	FString Body;
	TSharedRef<TJsonWriter<>> Writer = TJsonWriterFactory<>::Create(&Body);
	FJsonSerializer::Serialize(Obj, Writer);

	SendAuthorizedJsonRequest(TEXT("POST"), TEXT("/api/ue/insert-ref"), Body,
		[OnComplete = MoveTemp(OnComplete)](bool bOk, int32 /*Code*/, FString RespBody) mutable
		{
			if (OnComplete)
			{
				OnComplete(bOk, bOk ? FString() : RespBody);
			}
		});
}

void FHexNoteDaemonManager::CreateDocForRef(
	const FString& Title,
	const FString& ParentPath,
	const FString& Content,
	TFunction<void(bool bOk, FString DocId, FString Error)> OnComplete)
{
	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	Obj->SetStringField(TEXT("title"), Title);
	if (!ParentPath.IsEmpty())
	{
		Obj->SetStringField(TEXT("parentPath"), ParentPath);
	}
	Obj->SetStringField(TEXT("content"), Content);

	FString Body;
	TSharedRef<TJsonWriter<>> Writer = TJsonWriterFactory<>::Create(&Body);
	FJsonSerializer::Serialize(Obj, Writer);

	SendAuthorizedJsonRequest(TEXT("POST"), TEXT("/api/ue/create-doc-for-ref"), Body,
		[OnComplete = MoveTemp(OnComplete)](bool bOk, int32 /*Code*/, FString RespBody) mutable
		{
			FString DocId;
			if (bOk)
			{
				TSharedPtr<FJsonObject> Root;
				TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(RespBody);
				if (FJsonSerializer::Deserialize(Reader, Root) && Root.IsValid())
				{
					const TSharedPtr<FJsonObject>* DocObj = nullptr;
					if (Root->TryGetObjectField(TEXT("doc"), DocObj) && DocObj && DocObj->IsValid())
					{
						(*DocObj)->TryGetStringField(TEXT("id"), DocId);
					}
					if (DocId.IsEmpty())
					{
						Root->TryGetStringField(TEXT("docId"), DocId);
					}
				}
			}
			if (OnComplete)
			{
				OnComplete(bOk, DocId, bOk ? FString() : RespBody);
			}
		});
}

void FHexNoteDaemonManager::RewriteRef(
	const FString& OldPath,
	const FString& NewPath,
	TFunction<void(bool bOk, TArray<FString> UpdatedDocIds, FString Error)> OnComplete)
{
	TSharedRef<FJsonObject> Obj = MakeShared<FJsonObject>();
	Obj->SetStringField(TEXT("oldPath"), OldPath);
	Obj->SetStringField(TEXT("newPath"), NewPath);

	FString Body;
	TSharedRef<TJsonWriter<>> Writer = TJsonWriterFactory<>::Create(&Body);
	FJsonSerializer::Serialize(Obj, Writer);

	SendAuthorizedJsonRequest(TEXT("POST"), TEXT("/api/ue/rewrite-ref"), Body,
		[OnComplete = MoveTemp(OnComplete)](bool bOk, int32 /*Code*/, FString RespBody) mutable
		{
			TArray<FString> UpdatedIds;
			if (bOk)
			{
				TSharedPtr<FJsonObject> Root;
				TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(RespBody);
				if (FJsonSerializer::Deserialize(Reader, Root) && Root.IsValid())
				{
					const TArray<TSharedPtr<FJsonValue>>* Arr = nullptr;
					if (Root->TryGetArrayField(TEXT("updatedDocIds"), Arr) && Arr)
					{
						for (const TSharedPtr<FJsonValue>& Val : *Arr)
						{
							FString IdStr;
							if (Val.IsValid() && Val->TryGetString(IdStr))
							{
								UpdatedIds.Add(IdStr);
							}
						}
					}
				}
			}
			if (OnComplete)
			{
				OnComplete(bOk, MoveTemp(UpdatedIds), bOk ? FString() : RespBody);
			}
		});
}

void FHexNoteDaemonManager::Shutdown()
{
	if (bIsAlive.IsValid())
	{
		bIsAlive->Store(false);
	}
	StopPolling();
	PendingReadyCallbacks.Empty();
	UnregisterUEInstance();
	CloseSpawnedProcHandle();
}
