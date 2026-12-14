package compat

// Store aggregates all SillyTavern-compatible storage subsystems for a single user directory.
type Store struct {
	Dirs       *UserDirectories
	Characters *CharacterStore
	Chats      *ChatStore
	Worlds     *WorldStore
	Presets    *PresetStore
	Secrets    *SecretStore
}

// OpenStore initializes the SillyTavern-compatible user directory layout and opens all stores.
func OpenStore(dataRoot string, handle string) (*Store, error) {
	dirs, err := ResolveUserDirectories(dataRoot, handle)
	if err != nil {
		return nil, err
	}
	return &Store{
		Dirs:       dirs,
		Characters: NewCharacterStore(dirs),
		Chats:      NewChatStore(dirs),
		Worlds:     NewWorldStore(dirs),
		Presets:    NewPresetStore(dirs),
		Secrets:    NewSecretStore(dirs),
	}, nil
}
