// Copyright HexNote. All Rights Reserved.

using UnrealBuildTool;

public class HexNoteEditor : ModuleRules
{
	public HexNoteEditor(ReadOnlyTargetRules Target) : base(Target)
	{
		PCHUsage = ModuleRules.PCHUsageMode.UseExplicitOrSharedPCHs;

		PublicDependencyModuleNames.AddRange(new string[]
		{
			"Core",
			"CoreUObject",
			"Engine",
			"Slate",
			"SlateCore",
			"DeveloperSettings"
		});

		PrivateDependencyModuleNames.AddRange(new string[]
		{
			"ApplicationCore",
			"AssetRegistry",
			"AssetTools",
			"BlueprintGraph",
			"ContentBrowser",
			"ContentBrowserData",
			"DesktopPlatform",
			"EditorFramework",
			"GameplayTags",
			"GraphEditor",
			"HTTP",
			"HTTPServer",
			"ImageCore",
			"ImageWrapper",
			"InputCore",
			"Json",
			"JsonUtilities",
			"Kismet",
			"LevelEditor",
			"Networking",
			"Projects",
			"RenderCore",
			"Settings",
			"Sockets",
			"ToolMenus",
			"UnrealEd",
			"WebBrowser",
			"WorkspaceMenuStructure"
		});
	}
}
