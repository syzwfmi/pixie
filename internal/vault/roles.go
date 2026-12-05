package vault

// roles.go — capabilities по роли. Раньше было два бита «write/readonly», чего
// не хватало для «может удалять, но не чистить корзину». Права считаются в
// одном месте (capsOf) и используются и серверными проверками, и клиентом —
// UI и API не расходятся.

// Capabilities — что разрешено текущему пользователю в этом запросе.
type Capabilities struct {
	Write     bool `json:"write"`      // правка и файловые операции
	Trash     bool `json:"trash"`      // удаление в корзину
	Purge     bool `json:"purge"`      // безвозвратная очистка корзины
	Restore   bool `json:"restore"`    // восстановление из корзины
	ReadTrash bool `json:"read_trash"` // видеть страницу корзины
}

// capsOf — права роли. Гость только читает; editor (ограниченный аккаунт)
// правит, удаляет в корзину и может вернуть файл из неё, но не чистит корзину
// безвозвратно; владелец делает всё, если vault не в режиме «только чтение».
func capsOf(role Role, readOnly bool) Capabilities {
	// Режим «только чтение» выключает запись целиком: если владелец не может
	// удалять, смотреть корзину с кнопками ему тоже незачем.
	if readOnly && role != RoleGuest && role != RoleNone {
		return Capabilities{}
	}
	switch role {
	case RoleOwner:
		c := Capabilities{Write: true, Trash: true, Purge: true, Restore: true, ReadTrash: true}
		if readOnly {
			c.Write = false
			c.Trash = false
		}
		return c
	case RoleEditor:
		// Restore — «отменить удаление», а не «стереть навсегда»: редактору
		// это можно, Purge — нет.
		return Capabilities{Write: true, Trash: true, Restore: true, ReadTrash: true}
	case RoleGuest:
		return Capabilities{}
	}
	return Capabilities{}
}