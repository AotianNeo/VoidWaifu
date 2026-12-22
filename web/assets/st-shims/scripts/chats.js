const rt = globalThis.__VW_ST_RUNTIME__;
export const { getCurrentEntityId, saveChat, saveMetadata, openCharacterChat } = rt;

export const getFileAttachment = async (url) => (await rt.doExtrasFetch(url)).text();
export const getDataBankAttachments = () => rt.extensionSettings.attachments ?? [];
export async function hideChatMessageRange(start, end, unhide) {
    for (const m of rt.chat.slice(start, end + 1)) m.is_system = !unhide;
    await rt.saveChat();
    rt.printMessages();
}
export const hideChatMessage = (i) => hideChatMessageRange(i, i, false),
    unhideChatMessage = (i) => hideChatMessageRange(i, i, true);
