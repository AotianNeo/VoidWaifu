const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    CONNECT_API_MAP,
    registerSlashCommand,
    executeSlashCommands,
    executeSlashCommandsWithOptions,
    SlashCommandParser,
    SlashCommand,
    SlashCommandArgument,
    SlashCommandNamedArgument,
    ARGUMENT_TYPE,
    SlashCommandEnumValue,
} = rt;

export const parser = new SlashCommandParser();
export const executeSlashCommandsOnChatInput = executeSlashCommandsWithOptions;
export const sendMessageAs = (args, text) => SlashCommandParser.commands.sendas.callback(args, text);
export const sendNarratorMessage = (args, text) => SlashCommandParser.commands.sys.callback(args, text);
