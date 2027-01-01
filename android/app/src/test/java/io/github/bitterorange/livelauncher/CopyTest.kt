package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.recovery.AppState
import io.github.bitterorange.livelauncher.ui.Copy
import io.github.bitterorange.livelauncher.ui.Text
import io.github.bitterorange.livelauncher.ui.TextId
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment

/** The wording and the settings of the page for the display. */
@RunWith(RobolectricTestRunner::class)
class CopyTest {
    private val context = RuntimeEnvironment.getApplication()
    private var elder = false
    private val copy = Copy(context.resources) { elder }

    private fun texts() = TextId.entries.associateWith { copy.text(Text.Fixed(it)) }

    @Test
    fun elderCopyReplacesOnlyItsOwnSentences() {
        val normal = texts()
        assertEquals("一直这样时，请联系家人", normal[TextId.KEYSTORE_HELP_1])
        assertEquals("（设置的人：按确认键打开菜单）", normal[TextId.KEYSTORE_HELP_2])
        assertEquals("电视还没有绑定\n请联系家人", copy.text(R.string.binding_title))
        elder = true
        val changed = mapOf(
            TextId.KEYSTORE to "正在恢复，请稍等…",
            TextId.BOUND to "设置好了，马上开始播放",
            TextId.SERVER to "节目信号暂时断了",
            TextId.BUSY to "线路有点忙，请稍等",
            TextId.CLOCK to "正在对时间，请稍等",
            TextId.CLOCK_LONG to "电视的时间不对\n请联系家人",
            TextId.ACCOUNT to "这台电视需要重新设置\n请联系家人",
            TextId.TLS to "连接设置有问题\n请联系家人",
        )
        assertEquals(normal + changed, texts())
        assertEquals("电视还没设置好\n请联系家人", copy.text(R.string.binding_title))
        assertEquals("核对码", copy.text(R.string.binding_check_code))
    }

    @Test
    fun aLongWaitIsCountedInMinutesForElders() {
        fun retry(seconds: Int) = copy.text(Text.Retry(seconds))
        assertEquals("300 秒后自动重试", retry(300))
        elder = true
        assertEquals("1 秒后再连一次", retry(1))
        assertEquals("90 秒后再连一次", retry(90))
        assertEquals("大约 2 分钟后再连一次", retry(91))
        assertEquals("大约 2 分钟后再连一次", retry(120))
        assertEquals("大约 3 分钟后再连一次", retry(121))
    }

    @Test
    fun theChoicesAreKeptAndUnknownOnesMeanTheDefault() {
        val state = AppState(context)
        assertEquals(LoaderChoice.ORBIT, state.loader)
        assertFalse(state.elderCopy)
        for (choice in LoaderChoice.entries) {
            state.loader = choice
            assertEquals(choice, AppState(context).loader)
        }
        state.elderCopy = true
        assertTrue(AppState(context).elderCopy)
        val stored = context.getSharedPreferences("state", 0)
        assertEquals("random", stored.getString("loader", null))
        stored.edit().putString("loader", "spiral").commit()
        assertEquals(LoaderChoice.ORBIT, state.loader)
    }
}
