// 会话头像：频道 / 群组 / 用户都取真实头像，没有头像才退回类型图标。
import {useEffect, useState} from "react";
import {chats} from "./api";
import type {Chat} from "./api";

// 头像缓存按会话 ID 存 data URI，切页面回来不重复请求。
const cache = new Map<number, string>();

// 会话列表一次 50 条，头像逐张拉会打满连接；这里用 4 条通道排队。
const MAX_PARALLEL = 4;
let running = 0;
const queue: Array<() => Promise<void>> = [];

function pump() {
    while (running < MAX_PARALLEL && queue.length > 0) {
        const task = queue.shift()!;
        running += 1;
        void task().finally(() => {
            running -= 1;
            pump();
        });
    }
}

/** requestAvatar 排队取一张头像，返回取消函数。 */
function requestAvatar(
    chatId: number,
    apply: (src: string, failed: boolean) => void
) {
    let alive = true;
    queue.push(async () => {
        try {
            const data = await chats.avatar(chatId);
            cache.set(chatId, data);
            if (alive) {
                apply(data, false);
            }
        } catch {
            if (alive) {
                apply("", true);
            }
        }
    });
    pump();
    return () => {
        alive = false;
    };
}

/** AvatarIcon 是 chat.type 对应的兜底图标。 */
export function avatarGlyph(type: string) {
    switch (type) {
        case "channel":
            return "📢";
        case "group":
            return "👥";
        case "bot":
            return "🤖";
        default:
            return "👤";
    }
}

export function ChatAvatar({
    chat,
    size = 38,
}: {
    chat: Chat;
    size?: number;
}) {
    const [src, setSrc] = useState(cache.get(chat.id) ?? "");
    const [failed, setFailed] = useState(false);

    useEffect(() => {
        if (src || failed || !chat.hasAvatar) {
            return;
        }
        return requestAvatar(chat.id, (next, bad) => {
            if (bad) {
                setFailed(true);
                return;
            }
            setSrc(next);
        });
    }, [chat.id, chat.hasAvatar, src, failed]);

    const style = {width: size, height: size};

    if (src) {
        return (
            <img
                className="avatar avatar-img"
                style={style}
                src={src}
                alt=""
                title={chat.title}
            />
        );
    }
    return (
        <div
            className={`avatar avatar-${chat.type}`}
            style={style}
            title={chat.type}
        >
            {avatarGlyph(chat.type)}
        </div>
    );
}